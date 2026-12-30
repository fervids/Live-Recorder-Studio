package recorder

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Endurance policy for multi-hour recordings. CDN URLs expire, rotate, or
// get throttled while the creator stays live; the budget below lets a healthy
// session recover from arbitrarily many rotations over hours while still
// terminating a genuinely ended (or permanently throttled) stream instead of
// hammering the API/CDN forever.
const (
	// maxFailedAttemptsPerHour caps total failed capture attempts in a rolling
	// hour, independent of successes (prevents a flapping stream from looping).
	maxFailedAttemptsPerHour = 180
	// maxConsecutiveFailures caps failures without sustained healthy streaming.
	// Sustained success resets this counter (see healthyResetS).
	maxConsecutiveFailures = 24
	// healthyResetS is how long continuous bytes must flow before the
	// consecutive-failure budget is restored.
	healthyResetS  = 20.0
	refreshBaseS   = 0.5
	refreshMaxS    = 20.0
	throttleBaseS  = 2.0
	throttleMaxS   = 30.0
	maxRetryAfterS = 60.0
	// maxLiveURLs and maxFreshPerRefresh bound in-memory candidate growth for
	// very long sessions.
	maxLiveURLs               = 512
	maxFreshPerRefresh        = 8
	maxInitialResolveAttempts = 4
)

// failureBudget tracks reconnect/refresh pressure for a single capture session.
type failureBudget struct {
	windowStart time.Time
	hourly      int
	consecutive int
	refreshErrs int

	healthySince time.Time
	healthyBytes int64
	healthy      bool
}

func newFailureBudget() *failureBudget {
	return &failureBudget{windowStart: time.Now()}
}

func (b *failureBudget) noteFailure(now time.Time) {
	if now.Sub(b.windowStart) >= time.Hour {
		b.windowStart = now
		b.hourly = 0
	}
	b.hourly++
	b.consecutive++
	b.healthy = false
	b.healthySince = time.Time{}
	b.healthyBytes = 0
}

// noteBytes accumulates bytes from an active connection; only sustained
// delivery (both time and volume) restores the consecutive-failure budget.
func (b *failureBudget) noteBytes(now time.Time, n int64, minBytes int64) bool {
	if b.healthy {
		return false
	}
	if b.healthySince.IsZero() {
		b.healthySince = now
		b.healthyBytes = 0
	}
	b.healthyBytes += n
	if b.healthyBytes >= minBytes && now.Sub(b.healthySince).Seconds() >= healthyResetS {
		b.healthy = true
		b.consecutive = 0
		b.refreshErrs = 0
		return true
	}
	return false
}

func (b *failureBudget) exceeded(now time.Time) (bool, string) {
	if now.Sub(b.windowStart) >= time.Hour {
		b.windowStart = now
		b.hourly = 0
	}
	if b.consecutive >= maxConsecutiveFailures {
		return true, "too many consecutive reconnects without sustained stream data"
	}
	if b.hourly >= maxFailedAttemptsPerHour {
		return true, "too many failed stream attempts in the last hour"
	}
	return false, ""
}

// refreshBackoff returns a jittered, rate-limit-aware delay in seconds.
// Retry-After is honored (plus jitter to desynchronize concurrent recordings)
// up to maxRetryAfterS; otherwise exponential backoff with jitter is used.
func refreshBackoff(failures int, throttled bool, retryAfter string) float64 {
	if ra, ok := pacing.RetryAfterSeconds(retryAfter, float64(time.Now().Unix())); ok && ra > 0 {
		capped := math.Min(ra, maxRetryAfterS)
		return math.Min(capped*(0.9+randFloat()*0.35), maxRetryAfterS)
	}
	if !throttled {
		return exponentialBackoff(failures, refreshBaseS, refreshMaxS)
	}
	return math.Min(exponentialBackoff(failures, throttleBaseS, throttleMaxS), throttleMaxS)
}

func exponentialBackoff(failures int, base, capS float64) float64 {
	n := failures - 1
	if n < 0 {
		n = 0
	}
	if n > 16 {
		n = 16
	}
	d := base * math.Pow(2, float64(n))
	if d > capS {
		d = capS
	}
	// Full-ish jitter (0.75–1.25x) so several recordings backing off from
	// the same rate limit do not retry in lockstep.
	return d * (0.75 + randFloat()*0.5)
}

// retryAfterOf extracts Retry-After from API rate-limit errors.
func retryAfterOf(err error) string {
	var rl *tiktok.RateLimitedError
	if errors.As(err, &rl) {
		return rl.RetryAfter
	}
	return ""
}

// isThrottleStatus marks CDN/API responses that mean "slow down" rather than
// "the live is over".
func isThrottleStatus(status int) bool {
	return status == 401 || status == 403 || status == 429 || (status >= 500 && status <= 599)
}

// isPermanentResolveError distinguishes API rate limits / transport failures
// from a definitive "this user/room cannot be resolved" error.
func isPermanentResolveError(err error) bool {
	var rl *tiktok.RateLimitedError
	if errors.As(err, &rl) {
		return false
	}
	return !isRetryableNetworkError(err)
}

// hlsFailureStatus inspects ffmpeg stderr for HTTP status lines
// (e.g. "Server returned 403 Forbidden", "HTTP error 404 Not Found", "429").
func hlsFailureStatus(stderr string) int {
	low := strings.ToLower(stderr)
	markers := map[int][]string{
		401: {"401 unauthorized", "server returned 401"},
		403: {"403 forbidden", "server returned 403"},
		404: {"404 not found", "server returned 404"},
		410: {"410 gone", "server returned 410"},
		429: {"429 too many requests", "server returned 429", "retry-after"},
		500: {"500 internal server error", "server returned 500"},
		502: {"502 bad gateway", "server returned 502"},
		503: {"503 service unavailable", "server returned 503"},
		504: {"504 gateway timeout", "server returned 504"},
	}
	for _, status := range []int{401, 403, 404, 410, 429, 500, 502, 503, 504} {
		for _, m := range markers[status] {
			if strings.Contains(low, m) {
				return status
			}
		}
	}
	if strings.Contains(low, "http error 5") || strings.Contains(low, "server returned 5xx") {
		return 503
	}
	return 0
}

// stopContext returns a context canceled as soon as Stop is requested.
func (j *Job) stopContext() context.Context {
	if j.lifecycleCtx != nil {
		return j.lifecycleCtx
	}
	return context.Background()
}

// resolveOnce serializes room-liveness/stream-resolution calls per job
// (single-flight) and ties them to the job's stop context.
func (j *Job) resolveOnce(api API, roomID, user string) (alive, known bool, streams []tiktok.Stream, err error) {
	if api == nil || j.isStopped() {
		return false, false, nil, nil
	}
	j.resolveMu.Lock()
	defer j.resolveMu.Unlock()
	if j.isStopped() {
		return false, false, nil, nil
	}
	alive, _, streams, err = api.ResolveStream(j.stopContext(), roomID, user)
	return alive, err == nil, streams, err
}

// resolveResult holds the outcome of a candidate refresh.
type resolveResult struct {
	alive      bool
	known      bool
	roomID     string
	streams    []tiktok.Stream
	err        error
	retryAfter string
}

// resolveFreshStreams performs a single-flight refresh of candidate URLs.
// When the current room reports offline, it also checks whether the creator
// moved to a new room ID (common when a creator restarts a live).
func (j *Job) resolveFreshStreams(api API, roomID, user string) resolveResult {
	res := resolveResult{roomID: roomID}
	if api == nil || j.isStopped() {
		return res
	}
	j.refreshMu.Lock()
	defer j.refreshMu.Unlock()
	if j.isStopped() {
		return res
	}
	alive, known, streams, err := j.resolveOnce(api, roomID, user)
	res.alive, res.known, res.streams, res.err = alive, known, streams, err
	res.retryAfter = retryAfterOf(err)
	if known && !alive && user != "" && api != nil {
		// Only re-check the room ID when the old room is confirmed offline;
		// an unknown/rate-limited response must not trigger extra API calls.
		if newID, idErr := api.GetRoomIDFromUser(j.stopContext(), user); idErr == nil && newID != "" && newID != roomID {
			a2, k2, s2, e2 := j.resolveOnce(api, newID, user)
			if k2 && a2 {
				j.setStats(func(s *Stats) { s.RoomID = newID })
				j.emit("log", "Creator moved to a new live room — following the new stream…")
				res.alive, res.known, res.roomID, res.streams, res.err = a2, k2, newID, s2, e2
				res.retryAfter = retryAfterOf(e2)
			}
		}
	}
	return res
}

// waitBackoff sleeps with jitter while honoring stop requests.
func (j *Job) waitBackoff(seconds float64, spread, low float64) bool {
	if j.waitFn != nil {
		return j.waitFn(seconds, spread, low)
	}
	return j.waitJittered(seconds, spread, low)
}

// durationRemaining returns the seconds left in a session and whether the
// DurationSec limit has been reached. Zero, false means no duration limit.
func (j *Job) durationRemaining(sessionStart time.Time) (float64, bool) {
	if j.DurationSec <= 0 {
		return 0, false
	}
	remaining := float64(j.DurationSec) - time.Since(sessionStart).Seconds()
	return remaining, remaining <= 0
}

// captureSession holds the shared refresh/reconnect state for one FLV or HLS
// capture session, so URL expiry and throttling are handled consistently.
type captureSession struct {
	job            *Job
	api            API
	user, roomID   string
	liveURLs       []string
	tried          map[string]bool
	budget         *failureBudget
	lastStatus     int
	lastRetryAfter string
	started        time.Time
}

func newCaptureSession(j *Job, api API, user, roomID string, liveURLs []string) *captureSession {
	return &captureSession{
		job:      j,
		api:      api,
		user:     user,
		roomID:   roomID,
		liveURLs: liveURLs,
		tried:    map[string]bool{},
		budget:   newFailureBudget(),
		started:  time.Now(),
	}
}

// cappedDelay clamps a backoff to the session's remaining DurationSec and
// reports whether the session has already run out of time.
func (s *captureSession) cappedDelay(seconds, spread float64) (float64, bool) {
	if s.job.isStopped() {
		return 0, true
	}
	if s.job.DurationSec > 0 {
		remaining, done := s.job.durationRemaining(s.started)
		if done {
			s.job.emit("log", fmt.Sprintf("Duration limit reached (%ds).", s.job.DurationSec))
			s.job.setStats(func(st *Stats) {
				st.Status = "stopped"
				st.Message = "Stopped: duration limit reached"
			})
			s.job.pushStats()
			return 0, true
		}
		// waitJittered can overshoot by up to (1+spread), so divide to keep
		// even the jittered wait inside the remaining duration.
		capS := remaining
		if spread > 0 {
			capS = remaining / (1 + spread)
		}
		seconds = math.Min(seconds, capS)
	}
	return seconds, false
}

// waitCapped backs off (honoring the test waitFn) without exceeding the
// session's remaining DurationSec, returning true when stopped or out of time.
func (s *captureSession) waitCapped(seconds, spread, low float64) bool {
	d, done := s.cappedDelay(seconds, spread)
	if done {
		return true
	}
	return s.job.waitBackoff(d, spread, low)
}

// waitCappedReal is waitCapped without the test waitFn override: used for
// network-error retries where real elapsed time drives stall detection.
func (s *captureSession) waitCappedReal(seconds, spread, low float64) bool {
	d, done := s.cappedDelay(seconds, spread)
	if done {
		return true
	}
	return s.job.waitJittered(d, spread, low)
}

func (s *captureSession) noteAttempt(url string) {
	s.tried[url] = true
}

func (s *captureSession) noteFailure(now time.Time) {
	s.budget.noteFailure(now)
}

// addFresh appends newly signed/discovered candidate URLs, ignoring ones
// already tried or queued. Returns the number appended.
func (s *captureSession) addFresh(streams []tiktok.Stream) int {
	seen := make(map[string]bool, len(s.liveURLs)+len(s.tried))
	for _, u := range s.liveURLs {
		seen[u] = true
	}
	for u := range s.tried {
		seen[u] = true
	}
	added := 0
	for _, u := range usableFromStreams(streams) {
		if seen[u] {
			continue
		}
		seen[u] = true
		s.liveURLs = append(s.liveURLs, u)
		added++
		if added >= maxFreshPerRefresh || len(s.liveURLs) >= maxLiveURLs {
			break
		}
	}
	if added > 0 {
		s.job.setStats(func(st *Stats) { st.LiveURLTotal = len(s.liveURLs) })
	}
	return added
}

// checkLive mirrors the room-still-live verification, optionally appending
// fresh candidate URLs discovered by ResolveStream.
func (s *captureSession) checkLive(appendFresh bool) (alive, known bool) {
	alive, known, streams, err := s.job.resolveOnce(s.api, s.roomID, s.user)
	// Always refresh the hint (empty on success) so an old Retry-After from a
	// previous episode cannot delay later reconnects.
	s.lastRetryAfter = retryAfterOf(err)
	if appendFresh && known && alive {
		s.addFresh(streams)
	}
	return alive, known
}

// refreshOnExhaustion is called when no untried candidate remains for the
// current capture attempt. It enforces the failure budget, waits with
// rate-limit-aware jittered backoff, verifies the room is still live, and
// fetches fresh candidate URLs. It returns true when the capture loop should
// continue (with fresh or retried candidates), or false with a human-readable
// reason when the session should finish.
func (s *captureSession) refreshOnExhaustion(currentURL string, lastErr error) (bool, string) {
	j := s.job
	if j.isStopped() {
		return false, "stopped"
	}
	if exceeded, reason := s.budget.exceeded(time.Now()); exceeded {
		s.stopWithReason(reason)
		return false, reason
	}
	status := httpStatusOf(lastErr)
	if status == 0 {
		status = s.lastStatus
	}
	retryAfter := s.lastRetryAfter
	if ra := retryAfterOf(lastErr); ra != "" {
		retryAfter = ra
	}
	// The hint is single-use: consume it before the backoff and let the
	// resolve below record the next episode's value.
	s.lastRetryAfter = ""
	throttled := isThrottleStatus(status)
	if throttled && s.api != nil {
		// A 401/403/429 can be a stale pooled session or expired token;
		// invalidate connections before re-resolving and reconnecting.
		s.api.RefreshSessions()
	}
	delay := refreshBackoff(s.budget.consecutive+1, throttled, retryAfter)
	if status != 0 {
		j.emit("log", fmt.Sprintf("Stream returned HTTP %d — backing off %.1fs and refreshing…", status, delay))
	} else {
		j.emit("log", fmt.Sprintf("Stream candidates exhausted — backing off %.1fs and refreshing…", delay))
	}
	j.setStats(func(st *Stats) { st.Message = "Reconnecting — refreshing stream…" })
	if s.waitCapped(delay, 0.25, 0.75) {
		return false, "stopped"
	}
	if j.isStopped() {
		return false, "stopped"
	}

	res := j.resolveFreshStreams(s.api, s.roomID, s.user)
	if res.roomID != "" && res.roomID != s.roomID {
		s.roomID = res.roomID
	}
	s.lastRetryAfter = res.retryAfter
	if res.known && !res.alive {
		return false, "Live stream ended — saving the recording…"
	}
	if res.known && res.alive {
		s.budget.refreshErrs = 0
		added := s.addFresh(res.streams)
		if added > 0 {
			j.setStats(func(st *Stats) { st.Message = "Recording…" })
			j.emit("log", fmt.Sprintf("Stream URL refreshed — %d new candidate(s)…", added))
			return true, ""
		}
	} else {
		s.budget.refreshErrs++
	}
	// No fresh URLs: allow a bounded reconnect for transient throttle/network/
	// unknown-status failures. If the resolver still returned valid streams
	// but they were already tried earlier (same URL strings), rotate among
	// them instead of retrying only the last candidate forever.
	if currentURL == "" || len(s.liveURLs) >= maxLiveURLs || s.budget.consecutive+1 >= maxConsecutiveFailures {
		reason := "no fresh stream URLs available"
		if exceeded, r := s.budget.exceeded(time.Now()); exceeded {
			reason = r
		} else if s.budget.consecutive+1 >= maxConsecutiveFailures {
			reason = "reconnect budget exhausted (no fresh stream URLs available)"
		}
		s.stopWithReason(reason)
		return false, reason
	}
	retryURL := currentURL
	for _, u := range usableFromStreams(res.streams) {
		if u != "" && u != currentURL {
			retryURL = u
			break
		}
	}
	s.liveURLs = append(s.liveURLs, retryURL)
	j.setStats(func(st *Stats) { st.LiveURLTotal = len(s.liveURLs) })
	return true, ""
}

func (s *captureSession) stopWithReason(reason string) {
	s.job.emit("log", "Reconnect budget exhausted — saving the recording…")
	s.job.setStats(func(st *Stats) { st.Status = "stopped"; st.Message = "Stopped: " + reason })
	s.job.pushStats()
}
