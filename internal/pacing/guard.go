package pacing

import (
	"math"
	"math/rand"
	"net/http"
	"sync"
	"time"
)

// Shared throttle guard constants. The guard coordinates outbound API traffic
// across all Pacer/Client/API instances in the process: a 429 observed by a
// live check must also hold back recorder resolves and preview refreshes.
const (
	guardBase429S      = 5.0   // matches backoffFloor429S
	guardBase403S      = 30.0  // matches backoffFloor403S (also used for WAF/challenge HTML)
	guardMaxAutoS      = 120.0 // sane cap for automatic exponential backoff
	guardMaxLevel      = 5     // 5 -> 10 -> 20 -> 40 -> 80 -> 120s
	guardCleanRecovery = 6     // clean outcomes needed to step backoff down one level
	guardSpreadMaxS    = 2.0   // release spread for concurrent waiters
	guardSlotStepS     = 0.06  // monotonic stagger on top of random spread
)

// Guard is a concurrency-safe, process-wide throttle barrier. It converts
// throttle observations (429/403/503, challenge/WAF HTML, Retry-After) into a
// single absolute "do not send before" timestamp plus an escalating backoff
// level that decays after clean traffic. Waiting callers are staggered so a
// wave of checks/recovers never retries in lockstep.
type Guard struct {
	mu           sync.Mutex
	clock        func() time.Time
	rng          *rand.Rand
	until        time.Time
	level        int
	cleanStreak  int
	lastThrottle time.Time
	waiterSeq    uint64
}

var globalGuard = NewGuard()

// GlobalGuard returns the process-wide throttle guard.
func GlobalGuard() *Guard { return globalGuard }

// ResetGlobalGuardForTest clears the process-wide guard state.
func ResetGlobalGuardForTest() { globalGuard.Reset() }

// NewGuard creates an independent guard (primarily for isolated tests).
func NewGuard() *Guard {
	g := &Guard{
		clock: time.Now,
		rng:   rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	return g
}

// SetClockForTest replaces the guard clock.
func (g *Guard) SetClockForTest(clock func() time.Time) {
	g.mu.Lock()
	g.clock = clock
	g.mu.Unlock()
}

// Reset forgets all cooldown/backoff state while preserving the clock.
func (g *Guard) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.until = time.Time{}
	g.level = 0
	g.cleanStreak = 0
	g.lastThrottle = time.Time{}
	g.waiterSeq = 0
}

// Level returns the current consecutive-throttle escalation level.
func (g *Guard) Level() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.level
}

// Remaining returns the unelapsed shared cooldown without reserving a slot.
func (g *Guard) Remaining() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.remainingLocked(g.clock())
}

func (g *Guard) remainingLocked(now time.Time) time.Duration {
	if now.Before(g.until) {
		return g.until.Sub(now)
	}
	return 0
}

// ClaimDelay returns how long the caller should wait before sending a request.
// It never releases a caller before the shared cooldown expires and adds a
// per-caller spread (random + monotonic slot) so concurrent callers wake at
// distinct times instead of stampeding.
func (g *Guard) ClaimDelay() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	rem := g.remainingLocked(now)
	if rem <= 0 {
		return 0
	}
	spread := math.Min(guardSpreadMaxS, rem.Seconds()*0.25)
	g.waiterSeq++
	slot := float64((g.waiterSeq-1)%10) * guardSlotStepS
	jitter := g.rng.Float64()*spread + slot
	return rem + time.Duration(jitter*float64(time.Second))
}

// Observe classifies one response and updates the shared guard accordingly.
// effective status should already map WAF/challenge HTML to 403. It returns
// the remaining shared cooldown after the update.
func (g *Guard) Observe(status int, headers http.Header, body []byte, respectRetryAfter bool, capS, adaptive float64) time.Duration {
	throttled := IsThrottleStatus(status) || (IsChallengeBody(body) && status < 400)
	retryAfter := ""
	if respectRetryAfter && headers != nil {
		retryAfter = headers.Get("Retry-After")
	}
	if throttled || retryAfter != "" {
		return g.ReportThrottle(status, headers, respectRetryAfter, capS, adaptive)
	}
	g.ReportClean()
	return g.Remaining()
}

// IsThrottleStatus reports statuses that mean the upstream is throttling us.
func IsThrottleStatus(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusForbidden ||
		status == http.StatusServiceUnavailable
}

// ReportThrottle extends the shared cooldown for a throttle signal. Concurrent
// observations from the same episode extend the deadline (max, never additive)
// without escalating the backoff level; a fresh episode after the cooldown
// expires escalates exponentially with jitter up to guardMaxAutoS. An explicit
// Retry-After (delta or HTTP date) is always honoured up to capS.
func (g *Guard) ReportThrottle(status int, headers http.Header, respectRetryAfter bool, capS, adaptive float64) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	capSeconds := math.Max(0, finite(capS, 1800.0))

	newEpisode := !now.Before(g.until) || now.Sub(g.lastThrottle) >= time.Duration(guardMaxAutoS*float64(time.Second))
	if newEpisode {
		if g.level < guardMaxLevel {
			g.level++
		}
		g.cleanStreak = 0
	}
	g.lastThrottle = now

	base := guardBase429S
	if status == http.StatusForbidden {
		base = guardBase403S
	}
	adaptive = math.Max(1.0, finite(adaptive, 1.0))
	backoff := base * math.Pow(2, float64(g.level-1)) * adaptive
	backoff *= 0.8 + 0.4*g.rng.Float64()
	backoff = math.Min(math.Max(backoff, base), guardMaxAutoS)

	if respectRetryAfter && headers != nil {
		if parsed, ok := RetryAfterSeconds(headers.Get("Retry-After"), float64(now.Unix())); ok {
			backoff = math.Max(backoff, math.Min(math.Max(0, parsed), capSeconds))
		}
	}

	until := now.Add(time.Duration(backoff * float64(time.Second)))
	if until.After(g.until) {
		g.until = until
	}
	return g.remainingLocked(now)
}

// ReportClean records a clean response. It never shortens an active cooldown,
// but decays the escalation level once enough clean traffic has arrived.
func (g *Guard) ReportClean() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.level == 0 {
		g.cleanStreak = 0
		return
	}
	g.cleanStreak++
	if g.cleanStreak >= guardCleanRecovery {
		g.level--
		g.cleanStreak = 0
	}
}
