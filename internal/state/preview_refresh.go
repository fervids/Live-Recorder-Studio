package state

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Rate-limit-aware preview URL refresh. Long sessions keep up to 36 preview
// tiles open; their signed CDN URLs expire and TikTok can answer 403/410/429/
// 503 or WAF challenges. All tiles for an account coalesce onto one in-flight
// ResolveStream call, refresh calls across accounts are capped and staggered,
// and the shared pacing Guard holds refreshes back during a throttle episode.

const (
	// PreviewRefreshCooldown is the minimum interval between refresh attempts
	// for one account (within the 45-90s target).
	PreviewRefreshCooldown = 60 * time.Second
	// PreviewStaleAfter is how old a live-check timestamp must be before
	// /api/preview considers its cached stream URLs stale.
	PreviewStaleAfter = 150 * time.Second

	previewRefreshMaxConcurrent = 2
	previewRefreshMinGlobalGap  = 1200 * time.Millisecond
	previewRefreshTimeoutCap    = 12 * time.Second
	previewFailureCooldownMin   = 3 * time.Second
	previewFailureCooldownMax   = 45 * time.Second
	previewFailureBackoffStep   = 30 * time.Second
	previewFailureBackoffMax    = 3
	previewCandidateFailTTL     = 2 * time.Minute
)

var (
	ErrPreviewRefreshCooldown    = errors.New("preview refresh in cooldown")
	ErrPreviewRefreshThrottled   = errors.New("preview refresh throttled")
	ErrPreviewRefreshUnavailable = errors.New("preview refresh unavailable")
	ErrPreviewRefreshCancelled   = errors.New("preview refresh cancelled")
)

// PreviewRefreshResult reports the streams to serve and why a refresh did not
// happen. Streams always holds the best cached/fresh list available, so the
// handler can fall back to cached URLs when Err is set.
type PreviewRefreshResult struct {
	Streams    []tiktok.Stream
	Err        error
	RetryAfter time.Duration
	Throttled  bool
	Refreshed  bool
}

type previewRefreshOutcome struct {
	err         error
	retryAfter  time.Duration
	throttled   bool
	refreshed   bool
	completedAt time.Time
}

// previewRefreshCall is a single-flight broadcast: the leader fills outcome
// before closing done, so every waiter sees the same result.
type previewRefreshCall struct {
	done    chan struct{}
	outcome previewRefreshOutcome
}

type previewRefreshCoordinator struct {
	mu           sync.Mutex
	inflight     map[string]*previewRefreshCall
	lastTry      map[string]time.Time
	lastSuccess  map[string]time.Time
	lastOutcome  map[string]previewRefreshOutcome
	failUntil    map[string]time.Time
	needRefresh  map[string]bool
	failStreak   map[string]int
	badCandidate map[string]map[string]time.Time
	nextGlobal   time.Time
	minGlobalGap time.Duration
	resolve      func(ctx context.Context, username, roomID string, cookieIdx *int64) liveinfo.Info

	sem chan struct{}
}

func newPreviewRefreshCoordinator() *previewRefreshCoordinator {
	return &previewRefreshCoordinator{
		inflight:     map[string]*previewRefreshCall{},
		lastTry:      map[string]time.Time{},
		lastSuccess:  map[string]time.Time{},
		lastOutcome:  map[string]previewRefreshOutcome{},
		failUntil:    map[string]time.Time{},
		needRefresh:  map[string]bool{},
		failStreak:   map[string]int{},
		badCandidate: map[string]map[string]time.Time{},
		minGlobalGap: previewRefreshMinGlobalGap,
		sem:          make(chan struct{}, previewRefreshMaxConcurrent),
	}
}

// previewRefreshers is keyed by *State (states are never copied), so this
// runtime coordination needs no new fields in the State struct.
var previewRefreshers sync.Map // map[*State]*previewRefreshCoordinator

func (s *State) previewRefresher() *previewRefreshCoordinator {
	if v, ok := previewRefreshers.Load(s); ok {
		return v.(*previewRefreshCoordinator)
	}
	v, _ := previewRefreshers.LoadOrStore(s, newPreviewRefreshCoordinator())
	return v.(*previewRefreshCoordinator)
}

func previewKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// SetPreviewResolverForTest replaces the ResolveStream path used by preview
// refreshes (tests only; nil in production). Passing nil restores the default
// check-equivalent liveinfo.Fetcher path.
func (s *State) SetPreviewResolverForTest(fn func(ctx context.Context, username, roomID string, cookieIdx *int64) liveinfo.Info) {
	c := s.previewRefresher()
	c.mu.Lock()
	c.resolve = fn
	c.mu.Unlock()
}

// ResetPreviewRefreshForTest clears all per-account refresh/cooldown state for
// this State (tests only).
func (s *State) ResetPreviewRefreshForTest() {
	c := s.previewRefresher()
	c.mu.Lock()
	c.inflight = map[string]*previewRefreshCall{}
	c.lastTry = map[string]time.Time{}
	c.lastSuccess = map[string]time.Time{}
	c.lastOutcome = map[string]previewRefreshOutcome{}
	c.failUntil = map[string]time.Time{}
	c.needRefresh = map[string]bool{}
	c.failStreak = map[string]int{}
	c.badCandidate = map[string]map[string]time.Time{}
	c.nextGlobal = time.Time{}
	c.mu.Unlock()
}

func (c *previewRefreshCoordinator) cooldownFor(key string) time.Duration {
	streak := max(0, c.failStreak[key]-1)
	if streak > previewFailureBackoffMax {
		streak = previewFailureBackoffMax
	}
	return PreviewRefreshCooldown + time.Duration(streak)*previewFailureBackoffStep
}

func (c *previewRefreshCoordinator) cooldownRemaining(key string) time.Duration {
	last, ok := c.lastTry[key]
	if !ok {
		return 0
	}
	return max(0, time.Until(last.Add(c.cooldownFor(key))))
}

// PreviewMediaCooldownRemaining reports how long direct /stream and /hls
// requests for name should be held back after a CDN failure. It lets browsers
// back off instead of reconnecting all 36 tiles at once.
func (s *State) PreviewMediaCooldownRemaining(name string) time.Duration {
	c := s.previewRefresher()
	key := previewKey(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	return max(0, time.Until(c.failUntil[key]))
}

// NotePreviewUpstreamFailure records a CDN failure (403/410/429/5xx/WAF) for
// name, marks its cached URLs as needing a refresh, and returns the media
// cooldown clients should observe. Throttle/challenge signals also feed the
// process-wide pacing Guard so checks and refreshes on other accounts pause.
func (s *State) NotePreviewUpstreamFailure(name string, status int, retryAfter time.Duration, challenge bool) time.Duration {
	key := previewKey(name)
	c := s.previewRefresher()
	now := time.Now()
	c.mu.Lock()
	c.needRefresh[key] = true
	// One episode of 36 tiles failing together counts as one failure, not 36:
	// otherwise refresh backoff would escalate instantly to its maximum.
	if !now.Before(c.failUntil[key]) {
		c.failStreak[key]++
		base := previewFailureCooldownMin
		if retryAfter > 0 {
			base = max(retryAfter, time.Second)
		} else if status == 429 || challenge {
			base = 5 * time.Second
		}
		base = min(base, previewFailureCooldownMax)
		c.failUntil[key] = now.Add(jitterPreviewDelay(base))
	}
	cooldown := max(0, time.Until(c.failUntil[key]))
	c.mu.Unlock()

	// Expired signature (plain 403/410) is an account-local URL problem, not
	// a site-wide throttle; only feed the shared Guard for real throttles.
	if status == 429 || challenge || (status >= 500 && retryAfter > 0) {
		effective := status
		if challenge && status < 400 {
			effective = http.StatusForbidden
		}
		hdr := http.Header{}
		if retryAfter > 0 {
			hdr.Set("Retry-After", fmt.Sprintf("%.0f", retryAfter.Seconds()))
		}
		pacing.GlobalGuard().ReportThrottle(effective, hdr, true, 300, 1)
	}
	return cooldown
}

// NotePreviewCandidateFailure remembers that one cached CDN URL failed so the
// next /api/preview can switch to another cached candidate without spending a
// TikTok API resolve while rate-limited.
func (s *State) NotePreviewCandidateFailure(name, rawURL string) {
	if rawURL == "" {
		return
	}
	c := s.previewRefresher()
	key := previewKey(name)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.badCandidate[key]
	if m == nil {
		m = map[string]time.Time{}
		c.badCandidate[key] = m
	}
	m[rawURL] = time.Now().Add(previewCandidateFailTTL)
}

// PickPreviewCandidate returns requested unless that cached URL recently
// failed, in which case it returns the first other candidate still fresh.
func (s *State) PickPreviewCandidate(name string, streams []tiktok.Stream, requested int) int {
	if len(streams) < 2 || requested < 0 || requested >= len(streams) {
		return requested
	}
	c := s.previewRefresher()
	key := previewKey(name)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	bad := c.badCandidate[key]
	isBad := func(u string) bool {
		if bad == nil || u == "" {
			return false
		}
		until, ok := bad[u]
		if !ok {
			return false
		}
		if !now.Before(until) {
			delete(bad, u)
			return false
		}
		return true
	}
	if !isBad(streams[requested].URL) {
		return requested
	}
	for i := range streams {
		if i != requested && !isBad(streams[i].URL) {
			return i
		}
	}
	return requested
}

func jitterPreviewDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	offset := (rand.Float64()*2 - 1) * 0.2 * float64(base)
	return max(time.Millisecond, time.Duration(float64(base)+offset))
}

func (s *State) defaultPreviewResolve(ctx context.Context, username, roomID string, cookieIdx *int64) liveinfo.Info {
	// Exact same cookies/device/proxy/profile/use_tikrec identity as checks.
	cookies, deviceID := s.cookieProfile(cookieIdx)
	return s.fetcherFor(cookies, deviceID).Fetch(ctx, username, "", roomID)
}

// shouldRefreshPreview decides whether cached streams for key are stale or
// were invalidated by a CDN failure. A zero lastChecked (test-injected cache)
// is treated as fresh unless a failure or force was signalled.
func (c *previewRefreshCoordinator) shouldRefresh(key string, lastChecked int64, force bool) bool {
	if force {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.needRefresh[key] {
		return true
	}
	return lastChecked > 0 && time.Since(time.Unix(lastChecked, 0)) > PreviewStaleAfter
}

// PreviewNeedsRefresh reports whether name's cached preview URLs are stale or
// were invalidated by a CDN failure, and should therefore be refreshed on the
// next /api/preview request.
func (s *State) PreviewNeedsRefresh(name string, force bool) bool {
	_, _, _, lastChecked, found := s.PreviewAccountState(name)
	if !found {
		return false
	}
	return s.previewRefresher().shouldRefresh(previewKey(name), lastChecked, force)
}

// RefreshPreviewStreams performs a single-flight, cooldown- and rate-limit-
// aware refresh of cached stream URLs for name. force bypasses the cache-age
// check but not the cooldown, shared Guard, or single-flight. On failure or
// throttle it returns the cached streams when available plus a retry hint.
func (s *State) RefreshPreviewStreams(ctx context.Context, name string, force bool) PreviewRefreshResult {
	if ctx == nil {
		ctx = context.Background()
	}
	enteredAt := time.Now()
	key := previewKey(name)
	c := s.previewRefresher()
	cached, username, cookieIdx, lastChecked, found := s.PreviewAccountState(name)
	if !found {
		return PreviewRefreshResult{}
	}
	if !c.shouldRefresh(key, lastChecked, force) {
		return PreviewRefreshResult{Streams: cached}
	}

	c.mu.Lock()
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-call.done:
		case <-ctx.Done():
			return PreviewRefreshResult{Streams: cached, Err: ErrPreviewRefreshCancelled}
		}
		streams, _, _, _, stillThere := s.PreviewAccountState(name)
		if !stillThere {
			return PreviewRefreshResult{}
		}
		outcome := call.outcome
		return PreviewRefreshResult{
			Streams:    streams,
			Err:        outcome.err,
			RetryAfter: outcome.retryAfter,
			Throttled:  outcome.throttled,
			Refreshed:  outcome.refreshed,
		}
	}
	if rem := c.cooldownRemaining(key); rem > 0 {
		outcome := c.lastOutcome[key]
		// A single-flight refresh that completed after this caller arrived
		// already produced fresh URLs: coalesce onto it instead of 503ing.
		if outcome.refreshed && outcome.completedAt.After(enteredAt) {
			c.mu.Unlock()
			latest, _, _, _, ok := s.PreviewAccountState(name)
			if !ok {
				return PreviewRefreshResult{}
			}
			return PreviewRefreshResult{Streams: latest, Refreshed: true}
		}
		c.mu.Unlock()
		latest, _, _, _, ok := s.PreviewAccountState(name)
		if !ok {
			return PreviewRefreshResult{}
		}
		return PreviewRefreshResult{
			Streams:    latest,
			Err:        ErrPreviewRefreshCooldown,
			RetryAfter: rem,
			Throttled:  true,
		}
	}
	if rem := pacing.GlobalGuard().Remaining(); rem > 0 {
		c.mu.Unlock()
		return PreviewRefreshResult{
			Streams:    cached,
			Err:        ErrPreviewRefreshThrottled,
			RetryAfter: rem,
			Throttled:  true,
		}
	}
	call := &previewRefreshCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.lastTry[key] = enteredAt
	resolve := c.resolve
	c.mu.Unlock()

	var result PreviewRefreshResult
	defer func() {
		outcome := previewRefreshOutcome{
			err:         result.Err,
			retryAfter:  result.RetryAfter,
			throttled:   result.Throttled,
			refreshed:   result.Refreshed,
			completedAt: time.Now(),
		}
		c.mu.Lock()
		c.lastOutcome[key] = outcome
		delete(c.inflight, key)
		// A caller that walked away before the resolver even started should
		// not put the account into a 60s cooldown without a real attempt.
		if errors.Is(result.Err, ErrPreviewRefreshCancelled) && !result.Refreshed {
			if started, ok := c.lastTry[key]; ok && started.Equal(enteredAt) {
				delete(c.lastTry, key)
			}
		}
		c.mu.Unlock()
		call.outcome = outcome
		close(call.done)
	}()

	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		result = PreviewRefreshResult{Streams: cached, Err: ErrPreviewRefreshCancelled}
		return result
	}

	// Stagger refresh starts globally so 12 accounts never resolve in lockstep.
	c.mu.Lock()
	startAt := time.Now()
	if startAt.Before(c.nextGlobal) {
		startAt = c.nextGlobal
	}
	c.nextGlobal = startAt.Add(c.minGlobalGap + jitterPreviewDelay(300*time.Millisecond))
	c.mu.Unlock()
	if wait := time.Until(startAt); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			result = PreviewRefreshResult{Streams: cached, Err: ErrPreviewRefreshCancelled}
			return result
		}
	}

	timeout := min(s.requestTimeoutS(), previewRefreshTimeoutCap.Seconds())
	if timeout <= 0 {
		timeout = previewRefreshTimeoutCap.Seconds()
	}
	// Once a refresh is actually resolving it is shared by every waiting
	// tile/request: detach it from the leader's HTTP request so one browser
	// closing a connection does not cancel the refresh for everyone else.
	// The bounded timeout still guarantees cleanup.
	resolveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(timeout*float64(time.Second)))
	defer cancel()

	// Snapshot room ID outside s.mu (PreviewAccountState does not expose it,
	// so read it here for the exact check-equivalent ResolveStream path).
	s.mu.Lock()
	acc := s.accounts[key]
	roomID := ""
	if acc != nil {
		roomID = acc.RoomID
		if roomID != "" && acc.RoomResolvedAt > 0 && float64(time.Now().Unix())-acc.RoomResolvedAt > 86400 {
			roomID = ""
		}
	}
	s.mu.Unlock()

	started := time.Now()
	if resolve == nil {
		resolve = s.defaultPreviewResolve
	}
	info := resolve(resolveCtx, username, roomID, cookieIdx)
	latencyMs := float64(time.Since(started).Milliseconds())

	status := 200
	if info.IsUnknown {
		status = classifyRefreshStatus(info.Error)
	}
	s.buildPacer().RecordOutcome("preview_refresh", status, latencyMs, nil)

	if len(info.Streams) > 0 && info.IsLive {
		s.applyPreviewRefresh(key, username, roomID, info)
		c.mu.Lock()
		c.needRefresh[key] = false
		delete(c.failUntil, key)
		delete(c.badCandidate, key)
		c.failStreak[key] = 0
		c.lastSuccess[key] = time.Now()
		c.mu.Unlock()
		result = PreviewRefreshResult{Streams: info.Streams, Refreshed: true}
		return result
	}

	// Refresh failed or reported offline: keep cached URLs when still usable
	// and let cooldown rate-limit the next attempt.
	throttled := status == 429 || status == 403 || status == 503
	retryAfter := c.cooldownFor(key)
	if throttled {
		guardDelay := pacing.GlobalGuard().ReportThrottle(status, nil, true, 300, 1)
		retryAfter = max(retryAfter, guardDelay)
	}
	c.mu.Lock()
	c.needRefresh[key] = true
	c.mu.Unlock()
	result = PreviewRefreshResult{
		Streams:    cached,
		Err:        ErrPreviewRefreshUnavailable,
		RetryAfter: retryAfter,
		Throttled:  throttled,
	}
	return result
}

func (s *State) applyPreviewRefresh(key, username, roomID string, info liveinfo.Info) {
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[key]
	if !ok {
		return
	}
	acc.Streams = append([]tiktok.Stream(nil), info.Streams...)
	acc.Live = true
	acc.LastChecked = time.Now().Unix()
	acc.Error = ""
	if info.RoomID != "" {
		acc.RoomID = info.RoomID
	} else if roomID != "" {
		acc.RoomID = roomID
	}
	if SanitizeUsername(info.Username) != "" {
		acc.Username = SanitizeUsername(info.Username)
	} else if username != "" {
		acc.Username = username
	}
}

func classifyRefreshStatus(errText string) int {
	low := strings.ToLower(errText)
	switch {
	case strings.Contains(low, "429"), strings.Contains(low, "rate limit"), strings.Contains(low, "rate-limit"):
		return 429
	case strings.Contains(low, "403"), strings.Contains(low, "waf"), strings.Contains(low, "captcha"), strings.Contains(low, "challenge"), strings.Contains(low, "forbidden"):
		return 403
	case strings.Contains(low, "503"), strings.Contains(low, "500"), strings.Contains(low, "502"), strings.Contains(low, "504"):
		return 503
	default:
		return 500
	}
}
