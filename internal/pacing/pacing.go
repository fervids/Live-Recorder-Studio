// Package pacing is the Go counterpart of src/http_utils/pacing.py:
// polite outbound pacing (per-context gaps, AIMD adaptation, Retry-After
// cooldowns). All delays are calculations; callers decide when to sleep.
package pacing

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const historySize = 200

const (
	adaptiveMultiplier  = 1.5
	adaptiveAdditive    = 0.05
	adaptiveMax         = 8.0
	p95SlowMs           = 5000.0
	cleanBeforeRecovery = 2
	backoffFloor429S    = 5.0
	backoffFloor403S    = 30.0
)

// Percentile mirrors pacing.percentile (nearest-rank).
func Percentile(values []float64, q float64) float64 {
	if len(values) == 0 {
		return 0
	}
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	idx := int(math.Ceil(q*float64(len(ordered)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx > len(ordered)-1 {
		idx = len(ordered) - 1
	}
	return ordered[idx]
}

// SlowSampleThreshold mirrors slow_sample_threshold.
func SlowSampleThreshold(sampleCount int, q float64) int {
	if q == 0 {
		q = 0.95
	}
	if sampleCount <= 0 {
		return 1
	}
	return sampleCount - int(math.Ceil(q*float64(sampleCount))) + 1
}

// Policy mirrors PacingPolicy defaults.
type Policy struct {
	Enabled                 bool
	MinGapMs                int
	GapJitterMs             int
	JitterProfile           string
	JitterCV                float64
	JitterMinS              float64
	JitterMaxS              float64
	BurstWindowS            float64
	BurstGapMs              int
	ReadingPauseProbability float64
	ReadingPauseMaxS        float64
	RespectRetryAfter       bool
	AdaptiveEnabled         bool
	RetryAfterCapS          float64
	MaxDetectDelayS         float64
	HumanWindowEnabled      bool
	ActiveHours             string
	QuietHoursScale         float64
	IdleProbability         float64
	IdleMaxS                float64
	PenaltyPerResponse      bool
}

func DefaultPolicy() Policy {
	return Policy{
		Enabled:                 true,
		MinGapMs:                500,
		GapJitterMs:             700,
		JitterProfile:           "lognormal",
		JitterCV:                0.35,
		JitterMinS:              3.0,
		JitterMaxS:              25.0,
		BurstWindowS:            1.5,
		BurstGapMs:              180,
		ReadingPauseProbability: 0.04,
		ReadingPauseMaxS:        8.0,
		RespectRetryAfter:       true,
		AdaptiveEnabled:         true,
		RetryAfterCapS:          1800.0,
		MaxDetectDelayS:         120.0,
		HumanWindowEnabled:      false,
		ActiveHours:             "09-23",
		QuietHoursScale:         3.0,
		IdleProbability:         0.1,
		IdleMaxS:                180.0,
		PenaltyPerResponse:      false,
	}
}

// RetryAfterSeconds parses a Retry-After header value (delta or HTTP date).
func RetryAfterSeconds(value any, nowEpoch float64) (float64, bool) {
	if value == nil {
		return 0, false
	}
	switch t := value.(type) {
	case bool:
		return 0, false
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return 0, false
		}
		return math.Max(0, t), true
	case int:
		return math.Max(0, float64(t)), true
	case int64:
		return math.Max(0, float64(t)), true
	case string:
		text := strings.TrimSpace(t)
		if text == "" {
			return 0, false
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return 0, false
			}
			return math.Max(0, f), true
		}
		when, err := http.ParseTime(text)
		if err != nil {
			return 0, false
		}
		ref := nowEpoch
		if ref == 0 {
			ref = float64(time.Now().Unix())
		}
		delta := float64(when.Unix()) - ref
		if math.IsNaN(delta) || math.IsInf(delta, 0) {
			return 0, false
		}
		return math.Max(0, delta), true
	case []byte:
		return RetryAfterSeconds(string(t), nowEpoch)
	}
	return 0, false
}

var activeHoursRe = regexp.MustCompile(`^\s*(\d{1,2})\s*-\s*(\d{1,2})\s*$`)

// Pacer mirrors RequestPacer. Clock/sleep/RNG are injectable for tests.
type Pacer struct {
	Policy Policy

	clock func() float64 // monotonic seconds
	sleep func(float64)
	rng   *rand.Rand

	mu             sync.Mutex
	lastCall       map[string]float64
	lastReturned   map[string]float64
	nextAllowed    map[string]float64
	latencies      []float64
	slowLatencyCnt int
	rateLimitHits  int
	adaptive       float64
	cleanStreak    int
	slowP95        bool
	cooldownUntil  float64
	wallAnchor     float64
	monoAnchor     float64
	guard          *Guard
	onOutcome      func(kind string, status int, latencyMs float64)
}

func NewPacer(policy Policy) *Pacer {
	start := time.Now()
	p := &Pacer{
		Policy:       policy,
		rng:          rand.New(rand.NewSource(time.Now().UnixNano())),
		lastCall:     map[string]float64{},
		lastReturned: map[string]float64{},
		nextAllowed:  map[string]float64{},
		adaptive:     1.0,
		wallAnchor:   float64(start.Unix()),
		monoAnchor:   0,
		guard:        GlobalGuard(),
	}
	p.clock = func() float64 { return time.Since(start).Seconds() }
	p.sleep = func(s float64) { time.Sleep(time.Duration(s * float64(time.Second))) }
	return p
}

func NewDefaultPacer() *Pacer { return NewPacer(DefaultPolicy()) }

// SetClockForTest replaces the monotonic clock (seconds).
func (p *Pacer) SetClockForTest(clock func() float64) {
	p.mu.Lock()
	p.clock = clock
	p.monoAnchor = clock()
	p.mu.Unlock()
}

func (p *Pacer) SetSleepForTest(sleep func(float64)) { p.sleep = sleep }

func (p *Pacer) SetRNGForTest(r *rand.Rand) {
	p.mu.Lock()
	p.rng = r
	p.mu.Unlock()
}

// Guard returns the shared throttle guard consulted by outbound callers.
func (p *Pacer) Guard() *Guard {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.guard == nil {
		return GlobalGuard()
	}
	return p.guard
}

// SetGuardForTest injects an isolated shared guard (nil restores the process
// global guard). This lets tests exercise cross-pacer throttling deterministically.
func (p *Pacer) SetGuardForTest(g *Guard) {
	p.mu.Lock()
	p.guard = g
	p.mu.Unlock()
}

// ClaimGuardDelay returns the staggered wait required by the shared guard,
// in seconds. Client.Pause takes the max of this and the local slot delay so
// overlapping local and shared cooldowns never double-sleep.
func (p *Pacer) ClaimGuardDelay() float64 {
	return p.Guard().ClaimDelay().Seconds()
}

func (p *Pacer) nowEpochLocked() float64 {
	return p.wallAnchor + (p.clock() - p.monoAnchor)
}

func finite(v float64, def float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return def
	}
	return v
}

// PhaseOffset mirrors phase_offset (stable SHA-256 based [0,1)).
func (p *Pacer) PhaseOffset(key string) float64 {
	sum := sha256.Sum256([]byte(key))
	n := binary.BigEndian.Uint64(sum[:8])
	return float64(n) / float64(1<<64)
}

func (p *Pacer) AdaptiveFactor() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.adaptive
}

func (p *Pacer) SetOutcomeHook(hook func(kind string, status int, latencyMs float64)) {
	p.mu.Lock()
	p.onOutcome = hook
	p.mu.Unlock()
}

func (p *Pacer) OutcomeHook() func(kind string, status int, latencyMs float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.onOutcome
}

func (p *Pacer) cooldownLocked() float64 {
	return math.Max(0, p.cooldownUntil-p.clock())
}

func (p *Pacer) CooldownRemaining() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cooldownLocked()
}

func (p *Pacer) setCooldownLocked(delay float64) {
	until := p.clock() + math.Max(0, delay)
	if until > p.cooldownUntil {
		p.cooldownUntil = until
	}
}

func (p *Pacer) lognormalLocked(meanS, cv, lo, hi float64) float64 {
	mean := math.Max(0, finite(meanS, 0))
	lo = math.Max(0, finite(lo, 0))
	hi = math.Max(lo, finite(hi, lo))
	if mean <= 0 {
		return lo
	}
	cv = math.Min(math.Max(0, finite(cv, 0.35)), 10.0)
	sigma := math.Sqrt(math.Log1p(cv * cv))
	mu := math.Log(math.Max(mean, 1e-9)) - (sigma*sigma)/2
	sample := math.Exp(mu + sigma*p.rng.NormFloat64())
	if math.IsNaN(sample) || math.IsInf(sample, 0) {
		sample = mean
	}
	return math.Min(hi, math.Max(lo, sample))
}

func (p *Pacer) gapDurationLocked(context string) float64 {
	policy := p.Policy
	minGapMs := math.Max(0, finite(float64(policy.MinGapMs), 500))
	jitterMs := math.Max(0, finite(float64(policy.GapJitterMs), 700))
	if jitterMs <= 0 {
		return math.Min((minGapMs/1000)*p.adaptive, 30.0)
	}
	now := p.clock()
	last, hasLast := p.lastCall[context]
	burstWindow := math.Max(0, finite(policy.BurstWindowS, 1.5))
	burstMeanS := math.Max(0, finite(float64(policy.BurstGapMs), 180)) / 1000
	if burstWindow > 0 && burstMeanS > 0 && hasLast && now-last >= 0 && now-last < burstWindow {
		gap := p.lognormalLocked(burstMeanS, 0.6, 0.05, 0.6)
		return math.Min(gap*p.adaptive, 10.0)
	}
	meanS := (minGapMs + jitterMs/2) / 1000
	lo := (minGapMs * 0.8) / 1000
	hi := meanS*5 + jitterMs/1000
	gap := p.lognormalLocked(meanS, finite(policy.JitterCV, 0.35), lo, hi)
	prob := math.Min(math.Max(0, finite(policy.ReadingPauseProbability, 0.04)), 1.0)
	if prob > 0 && p.rng.Float64() < prob {
		gap *= 1.8 + p.rng.Float64()*(3.5-1.8)
		gap = math.Min(gap, math.Max(hi, finite(policy.ReadingPauseMaxS, 8.0)))
	}
	return math.Min(math.Max(0, gap*p.adaptive), 30.0)
}

func (p *Pacer) claimSlotLocked(context string, gap float64) float64 {
	now := p.clock()
	prior, ok := p.nextAllowed[context]
	if !ok {
		slot := now + math.Max(0, gap)
		p.nextAllowed[context] = slot
		return math.Max(0, gap)
	}
	slot := math.Max(now, prior) + math.Max(0, gap)
	p.nextAllowed[context] = slot
	return math.Max(0, slot-now)
}

// NextGap mirrors next_gap (never sleeps).
func (p *Pacer) NextGap(context string) float64 {
	if !p.Policy.Enabled {
		if p.Policy.RespectRetryAfter {
			return p.CooldownRemaining()
		}
		return 0
	}
	p.mu.Lock()
	now := p.clock()
	last, hasLast := p.lastCall[context]
	prevDelay := p.lastReturned[context]
	gap := p.gapDurationLocked(context)
	p.lastCall[context] = now
	cooldown := 0.0
	if p.Policy.RespectRetryAfter {
		cooldown = p.cooldownLocked()
	}
	p.mu.Unlock()

	var result float64
	if !hasLast {
		result = cooldown
	} else if prevDelay > 0 && (now-last) >= prevDelay-1e-9 {
		result = gap + cooldown
	} else {
		result = math.Max(0, gap-(now-last)) + cooldown
	}
	p.mu.Lock()
	p.lastReturned[context] = result
	p.mu.Unlock()
	return result
}

// Reserve mirrors reserve (never sleeps).
func (p *Pacer) Reserve(context string) float64 {
	if !p.Policy.Enabled {
		if p.Policy.RespectRetryAfter {
			return p.CooldownRemaining()
		}
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	gap := p.gapDurationLocked(context)
	cooldown := 0.0
	if p.Policy.RespectRetryAfter {
		cooldown = p.cooldownLocked()
	}
	if _, ok := p.nextAllowed[context]; !ok {
		p.nextAllowed[context] = p.clock()
		return cooldown
	}
	return p.claimSlotLocked(context, gap) + cooldown
}

// Commit mirrors commit.
func (p *Pacer) Commit(context string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	when := p.clock()
	p.lastCall[context] = when
	if cur, ok := p.nextAllowed[context]; !ok || when >= cur {
		p.nextAllowed[context] = when
	}
}

// WaitTurn mirrors wait_turn.
func (p *Pacer) WaitTurn(context string) {
	delay := p.NextGap(context)
	if delay <= 0 {
		return
	}
	p.mu.Lock()
	slotDelay := p.claimSlotLocked(context, delay)
	p.mu.Unlock()
	p.sleep(slotDelay)
	p.mu.Lock()
	p.lastCall[context] = p.clock()
	p.mu.Unlock()
}

func isActiveHour(hour int, activeHours string) bool {
	m := activeHoursRe.FindStringSubmatch(activeHours)
	if m == nil {
		return true
	}
	start, _ := strconv.Atoi(m[1])
	end, _ := strconv.Atoi(m[2])
	start %= 24
	end %= 24
	if start == end {
		return true
	}
	if start < end {
		return hour >= start && hour < end
	}
	return hour >= start || hour < end
}

// NextDelay mirrors next_delay.
func (p *Pacer) NextDelay(baseSeconds float64, kind string) float64 {
	policy := p.Policy
	base := math.Min(math.Max(0, finite(baseSeconds, 0)), 1e9)
	if !policy.Enabled {
		return base
	}
	p.mu.Lock()
	cv := math.Min(math.Max(0, finite(policy.JitterCV, 0.35)), 100.0)
	low := math.Min(math.Max(0, finite(policy.JitterMinS, 3.0)), 1e9)
	high := math.Max(low, math.Min(math.Max(0, finite(policy.JitterMaxS, 25.0)), 1e9))
	var sample float64
	if strings.ToLower(policy.JitterProfile) == "uniform" {
		half := base * cv
		sample = policy.uniformRange(p.rng, math.Max(0, base-half), base+half)
	} else {
		sigma := math.Sqrt(math.Log1p(cv * cv))
		mu := math.Log(math.Max(base, 1e-6)) - (sigma*sigma)/2
		sample = math.Exp(mu + sigma*p.rng.NormFloat64())
	}
	if math.IsNaN(sample) || math.IsInf(sample, 0) {
		sample = base
	}
	delay := math.Min(high, math.Max(low, sample))
	delay *= p.adaptive

	if policy.HumanWindowEnabled {
		hour := time.Unix(int64(p.nowEpochLocked()), 0).Hour()
		if !isActiveHour(hour, policy.ActiveHours) {
			delay *= math.Max(1.0, finite(policy.QuietHoursScale, 3.0))
		}
		idleProb := math.Min(math.Max(0, finite(policy.IdleProbability, 0.1)), 1.0)
		if idleProb > 0 && p.rng.Float64() < idleProb {
			delay += p.rng.Float64() * math.Max(0, finite(policy.IdleMaxS, 180.0))
		}
	}
	cooldown := 0.0
	if policy.RespectRetryAfter {
		cooldown = p.cooldownLocked()
	}
	p.mu.Unlock()

	if kind == "live" || kind == "auto_record" {
		delay = math.Min(delay, math.Max(0, finite(policy.MaxDetectDelayS, 120.0)))
	}
	return math.Max(0, delay) + cooldown
}

func (pol Policy) uniformRange(r *rand.Rand, lo, hi float64) float64 {
	if hi <= lo {
		return lo
	}
	return lo + r.Float64()*(hi-lo)
}

func retryAfterHeader(headers http.Header) any {
	if headers == nil {
		return nil
	}
	if v := headers.Get("Retry-After"); v != "" {
		return v
	}
	return nil
}

// RetryDelay mirrors retry_delay. headers may be nil.
func (p *Pacer) RetryDelay(status int, headers http.Header, attempt int) float64 {
	policy := p.Policy
	code := status
	var raw any
	if headers != nil {
		raw = retryAfterHeader(headers)
	}
	if policy.RespectRetryAfter && raw != nil {
		p.mu.Lock()
		nowEpoch := p.nowEpochLocked()
		p.mu.Unlock()
		if parsed, ok := RetryAfterSeconds(raw, nowEpoch); ok {
			capS := math.Max(0, finite(policy.RetryAfterCapS, 1800.0))
			delay := math.Min(math.Max(0, parsed), capS)
			p.mu.Lock()
			p.setCooldownLocked(delay)
			guard := p.guard
			adaptive := p.adaptive
			p.mu.Unlock()
			if guard == nil {
				guard = GlobalGuard()
			}
			guard.ReportThrottle(code, headers, true, capS, adaptive)
			return delay
		}
	}
	capS := math.Max(0, finite(policy.RetryAfterCapS, 1800.0))
	floor := backoffFloor429S
	if code == 403 {
		floor = backoffFloor403S
	}
	floor = math.Min(floor, capS)
	shift := attempt
	if shift < 0 {
		shift = 0
	}
	if shift > 30 {
		shift = 30
	}
	ceiling := math.Min(float64(int64(1)<<uint(shift)), capS)
	ceiling = math.Max(ceiling, floor)
	p.mu.Lock()
	delay := (floor + p.rng.Float64()*(ceiling-floor)) * p.adaptive
	guard := p.guard
	adaptive := p.adaptive
	respectRetryAfter := p.Policy.RespectRetryAfter
	p.mu.Unlock()
	delay = math.Min(delay, capS)
	p.mu.Lock()
	p.setCooldownLocked(delay)
	p.mu.Unlock()
	if guard == nil {
		guard = GlobalGuard()
	}
	// Share the throttle with all other pacers so concurrent checks, resolves
	// and preview refreshes back off together instead of stampeding.
	guard.ReportThrottle(code, headers, respectRetryAfter, capS, adaptive)
	return math.Max(0, delay)
}

// RecordOutcome mirrors record_outcome.
func (p *Pacer) RecordOutcome(kind string, status int, latencyMs float64, retryAfter any) {
	latency := latencyMs
	if math.IsNaN(latency) || math.IsInf(latency, 0) {
		latency = 0
	}
	code := status

	p.mu.Lock()
	if len(p.latencies) >= historySize {
		if p.latencies[0] > p95SlowMs {
			p.slowLatencyCnt--
		}
		p.latencies = append([]float64(nil), p.latencies[1:]...)
	}
	p.latencies = append(p.latencies, latency)
	if latency > p95SlowMs {
		p.slowLatencyCnt++
	}
	throttled := IsThrottleStatus(code)
	var slow bool
	if p.Policy.PenaltyPerResponse {
		slow = !throttled && latency > p95SlowMs
	} else {
		slow = !throttled && p.slowLatencyCnt >= SlowSampleThreshold(len(p.latencies), 0.95)
	}
	penalise := throttled || (slow && (p.Policy.PenaltyPerResponse || !p.slowP95))
	if throttled {
		p.rateLimitHits++
	}
	if penalise {
		p.cleanStreak = 0
		if p.Policy.AdaptiveEnabled {
			p.adaptive = math.Min(adaptiveMax, p.adaptive*adaptiveMultiplier)
		}
	} else {
		p.cleanStreak++
		if p.Policy.AdaptiveEnabled && p.adaptive > 1.0 && p.cleanStreak >= cleanBeforeRecovery {
			p.adaptive = math.Max(1.0, p.adaptive-adaptiveAdditive)
		}
	}
	if slow && !p.slowP95 {
		p.slowP95 = true
	} else if !slow {
		p.slowP95 = false
	}
	if retryAfter != nil && p.Policy.RespectRetryAfter {
		if parsed, ok := RetryAfterSeconds(retryAfter, p.nowEpochLocked()); ok {
			capS := math.Max(0, finite(p.Policy.RetryAfterCapS, 1800.0))
			until := p.clock() + math.Min(math.Max(0, parsed), capS)
			if until > p.cooldownUntil {
				p.cooldownUntil = until
			}
		}
	}
	hook := p.onOutcome
	guard := p.guard
	adaptive := p.adaptive
	respectRetryAfter := p.Policy.RespectRetryAfter
	capS := math.Max(0, finite(p.Policy.RetryAfterCapS, 1800.0))
	p.mu.Unlock()

	if guard == nil {
		guard = GlobalGuard()
	}
	if throttled || (respectRetryAfter && retryAfter != nil) {
		var hdr http.Header
		if retryAfter != nil {
			hdr = http.Header{}
			switch v := retryAfter.(type) {
			case string:
				hdr.Set("Retry-After", v)
			case []byte:
				hdr.Set("Retry-After", string(v))
			default:
				hdr.Set("Retry-After", fmt.Sprint(v))
			}
		}
		guard.ReportThrottle(code, hdr, respectRetryAfter, capS, adaptive)
	} else {
		guard.ReportClean()
	}

	if hook != nil {
		defer func() { _ = recover() }()
		hook(kind, code, latency)
	}
}

// ObserveResponse records a full response (including body) for both local
// AIMD adaptation and the process-wide throttle guard. WAF/captcha/challenge
// HTML and HTML returned for XHR calls are treated as 403-like throttles so a
// redirect to a challenge page cools down all outbound callers. It returns the
// throttle backoff delay (0 for clean responses).
func (p *Pacer) ObserveResponse(kind string, status int, latencyMs float64, headers http.Header, body []byte) float64 {
	effective := status
	challenge := IsChallengeBody(body)
	if challenge && status < 400 {
		effective = http.StatusForbidden
	}
	var retryAfter any
	if headers != nil {
		retryAfter = retryAfterHeader(headers)
	}
	p.RecordOutcome(kind, effective, latencyMs, retryAfter)
	if !IsThrottleStatus(effective) && !challenge && retryAfter == nil {
		return 0
	}
	return p.RetryDelay(effective, headers, 0)
}
