package pacing

// Phase 5 ports from tests/test_http_humanize.py RequestPacerTests /
// RetryAfterTests cases not already covered by pacing_test.go, plus
// tests/test_fix_http.py coarse equivalents.

import (
	"math"
	"math/rand"
	"net/http"
	"testing"
	"time"
)

// phase5TestPacer builds a pacer over a caller-owned mutable clock.
func phase5TestPacer(policy Policy, now *float64, seed int64) *Pacer {
	p := NewPacer(policy)
	p.SetClockForTest(func() float64 { return *now })
	p.SetRNGForTest(rand.New(rand.NewSource(seed)))
	return p
}

// test_next_gap_is_lognormal_with_occasional_long_pause
func TestPhase5NextGapLognormalBounds(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 123)
	var sleeps []float64
	p.SetSleepForTest(func(s float64) { sleeps = append(sleeps, s) })

	p.Reserve("api")
	p.Commit("api")
	gaps := []float64{}
	for i := 0; i < 120; i++ {
		now += 3.0 // cold: beyond the burst window
		gaps = append(gaps, p.Reserve("api"))
		p.Commit("api")
	}
	if len(sleeps) != 0 {
		t.Fatalf("Reserve slept %v, want a pure calculation", sleeps)
	}
	minG, maxG, sum := math.Inf(1), 0.0, 0.0
	anyLong := false
	for _, g := range gaps {
		if g < minG {
			minG = g
		}
		if g > maxG {
			maxG = g
		}
		sum += g
		if g > 1.2 {
			anyLong = true
		}
		if g < 0.35 || g > 8.01 {
			t.Fatalf("cold gap %v outside [0.35, 8.01]", g)
		}
	}
	if maxG-minG <= 0.5 {
		t.Errorf("gap spread = %v, want jitter applied (>0.5)", maxG-minG)
	}
	if mean := sum / float64(len(gaps)); mean < 0.6 || mean > 1.6 {
		t.Errorf("mean cold gap = %v, want within [0.6, 1.6]", mean)
	}
	if !anyLong {
		t.Error("no long-tail gap > 1.2 in 120 samples (reading pauses missing)")
	}
}

// test_burst_gap_is_shorter_than_cold_gap
func TestPhase5BurstGapShorterThanCold(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 123)
	if d := p.Reserve("api"); d != 0 {
		t.Fatalf("first reserve = %v, want 0", d)
	}
	p.Commit("api")
	now += 0.05 // follow-up inside the burst window
	burst := p.Reserve("api")
	if burst <= 0 || burst > 0.65 {
		t.Errorf("burst gap = %v, want within (0, 0.65]", burst)
	}
	p.Commit("api")
	now += 10.0 // cold again after a lull
	if cold := p.Reserve("api"); cold < 0.35 {
		t.Errorf("cold gap = %v, want >= 0.35", cold)
	}
}

// test_disabled_pacing_yields_zero_gaps
func TestPhase5DisabledPacingZeroGaps(t *testing.T) {
	now := 1000.0
	policy := DefaultPolicy()
	policy.Enabled = false
	policy.RespectRetryAfter = false
	p := phase5TestPacer(policy, &now, 1)
	if d := p.NextGap("api"); d != 0 {
		t.Errorf("disabled NextGap = %v, want 0", d)
	}
	if d := p.NextGap("api"); d != 0 {
		t.Errorf("disabled NextGap (2nd) = %v, want 0", d)
	}
	var sleeps []float64
	p.SetSleepForTest(func(s float64) { sleeps = append(sleeps, s) })
	p.WaitTurn("api")
	if len(sleeps) != 0 {
		t.Errorf("disabled WaitTurn slept %v, want no sleep", sleeps)
	}
}

// test_wait_turn_sleeps_exactly_the_computed_gap
// Go's WaitTurn computes NextGap internally (no method stub seam), so this
// asserts the observable contract: one sleep of a positive computed delay.
func TestPhase5WaitTurnSleepsComputedGap(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 7)
	var sleeps []float64
	p.SetSleepForTest(func(s float64) { sleeps = append(sleeps, s) })
	p.NextGap("api") // prime lastCall so WaitTurn's gap is absolute, not first-call cooldown
	now += 0.01
	p.WaitTurn("api")
	if len(sleeps) != 1 {
		t.Fatalf("WaitTurn sleeps = %v, want exactly one sleep", sleeps)
	}
	if sleeps[0] <= 0 {
		t.Errorf("WaitTurn slept %v, want a positive computed gap", sleeps[0])
	}
}

// test_next_delay_is_bounded_and_centered_on_base (lognormal profile)
func TestPhase5NextDelayLognormalCentered(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 7)
	sum := 0.0
	for i := 0; i < 600; i++ {
		v := p.NextDelay(10.0, "api")
		if v < 3.0 || v > 25.0 {
			t.Fatalf("NextDelay = %v outside [3, 25]", v)
		}
		sum += v
	}
	if mean := sum / 600; math.Abs(mean-10.0) >= 3.0 {
		t.Errorf("mean NextDelay = %v, want within 3.0 of base 10", mean)
	}
}

// test_adaptive_factor_rises_after_429_and_decays_after_clean_calls
func TestPhase5Adaptive429RisesAndDecays(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 1)
	before := p.AdaptiveFactor()
	p.RecordOutcome("api", 429, 500, nil)
	throttled := p.AdaptiveFactor()
	if !(throttled > before) {
		t.Fatalf("adaptive after 429 = %v, want > %v", throttled, before)
	}
	for i := 0; i < 40; i++ {
		p.RecordOutcome("api", 200, 100, nil)
	}
	if got := p.AdaptiveFactor(); !(got < throttled) {
		t.Errorf("adaptive after 40 clean = %v, want < throttled %v (decay)", got, throttled)
	}
	if got := p.AdaptiveFactor(); got < 1.0 {
		t.Errorf("adaptive decayed below floor: %v", got)
	}
}

// test_retry_delay_honors_retry_after_and_clamps_to_cap
func TestPhase5RetryDelayHonorsRetryAfterAndCap(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 1) // RetryAfterCapS defaults to 1800
	h := http.Header{}
	h.Set("Retry-After", "5")
	delay := p.RetryDelay(429, h, 1)
	if math.Abs(delay-5.0) > 0.5 && delay != 5.0 {
		t.Errorf("retry-after delay = %v, want ~5", delay)
	}
	if cd := p.CooldownRemaining(); math.Abs(cd-5.0) > 0.5 && cd != 5.0 {
		t.Errorf("cooldown remaining = %v, want ~5", cd)
	}
	h2 := http.Header{}
	h2.Set("retry-after", "99999")
	delay = p.RetryDelay(503, h2, 1)
	if delay != 1800.0 {
		t.Errorf("clamped retry delay = %v, want 1800 (cap)", delay)
	}
	if cd := p.CooldownRemaining(); cd > 1800.0 {
		t.Errorf("cooldown %v exceeds cap 1800", cd)
	}
}

// test_retry_after_seconds_parses_numbers_strings_and_http_dates + rejects_garbage
func TestPhase5RetryAfterParsingTable(t *testing.T) {
	// Reference instant: 2026-01-02 03:04:05 UTC.
	now := float64(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Unix())
	for _, tc := range []struct {
		value any
		want  float64
	}{
		{7, 7.0},
		{"7", 7.0},
		{7.5, 7.5},
		{"7.5", 7.5},
		{"  7  ", 7.0},
	} {
		got, ok := RetryAfterSeconds(tc.value, now)
		if !ok || math.Abs(got-tc.want) > 1e-6 {
			t.Errorf("RetryAfterSeconds(%v) = %v,%v, want %v,true", tc.value, got, ok, tc.want)
		}
	}
	httpDate := time.Date(2026, 1, 2, 3, 5, 10, 0, time.UTC).Format(http.TimeFormat)
	if got, ok := RetryAfterSeconds(httpDate, now); !ok || math.Abs(got-65.0) > 1e-6 {
		t.Errorf("RetryAfterSeconds(http-date) = %v,%v, want 65,true", got, ok)
	}
	for _, value := range []any{nil, "", "   ", "garbage", "not-a-date", "Sun, 99 Jan 2026 03:04:05 GMT"} {
		if got, ok := RetryAfterSeconds(value, now); ok {
			t.Errorf("RetryAfterSeconds(%q) = %v,true, want rejection", value, got)
		}
	}
}

// test_phase_offset_is_bounded_and_stable_across_instances
func TestPhase5PhaseOffsetAcrossInstances(t *testing.T) {
	now := 1000.0
	first := phase5TestPacer(DefaultPolicy(), &now, 1)
	second := phase5TestPacer(DefaultPolicy(), &now, 999)
	for _, key := range []string{"creator", "room-42", ""} {
		v := first.PhaseOffset(key)
		if v < 0.0 || v >= 1.0 {
			t.Errorf("PhaseOffset(%q) = %v outside [0,1)", key, v)
		}
		if other := second.PhaseOffset(key); other != v {
			t.Errorf("PhaseOffset(%q) differs across instances: %v vs %v", key, v, other)
		}
	}
}

// test_cooldown_is_included_in_gap_reserve_and_next_delay
func TestPhase5CooldownIncludedInGap(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 1)
	h := http.Header{}
	h.Set("Retry-After", "5")
	p.RetryDelay(429, h, 0) // sets a 5s cooldown at the frozen clock
	if got := p.NextGap("api"); got != 5.0 {
		t.Errorf("first NextGap under cooldown = %v, want exactly the 5s cooldown", got)
	}
	p2 := phase5TestPacer(DefaultPolicy(), &now, 1)
	p2.RetryDelay(429, h, 0)
	if got := p2.Reserve("api"); got != 5.0 {
		t.Errorf("first Reserve under cooldown = %v, want exactly the 5s cooldown", got)
	}
}

// test_record_outcome_caps_retry_after_cooldown
func TestPhase5RecordOutcomeCapsRetryAfter(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 1)
	p.RecordOutcome("api", 200, 100, "99999")
	if cd := p.CooldownRemaining(); cd != 1800.0 {
		t.Errorf("cooldown from oversized Retry-After = %v, want capped 1800", cd)
	}
}

// test_non_finite_inputs_never_overflow
func TestPhase5NonFiniteInputsNeverOverflow(t *testing.T) {
	now := 1000.0
	p := phase5TestPacer(DefaultPolicy(), &now, 1)
	for _, base := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		d := p.NextDelay(base, "api")
		if math.IsNaN(d) || math.IsInf(d, 0) || d < 0 {
			t.Errorf("NextDelay(%v) = %v, want a finite non-negative delay", base, d)
		}
	}
	if _, ok := RetryAfterSeconds(math.NaN(), now); ok {
		t.Error("RetryAfterSeconds(NaN) accepted, want rejection")
	}
	if _, ok := RetryAfterSeconds(math.Inf(1), now); ok {
		t.Error("RetryAfterSeconds(+Inf) accepted, want rejection")
	}
}
