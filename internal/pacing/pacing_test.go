package pacing

import (
	"math/rand"
	"net/http"
	"testing"
)

func frozenPacer(policy Policy) *Pacer {
	p := NewPacer(policy)
	now := 1000.0
	p.SetClockForTest(func() float64 { return now })
	p.SetRNGForTest(rand.New(rand.NewSource(42)))
	return p
}

func TestPercentile(t *testing.T) {
	if got := Percentile([]float64{10, 20}, 0.95); got != 20 {
		t.Errorf("p95 = %v want 20", got)
	}
	if got := Percentile(nil, 0.95); got != 0 {
		t.Errorf("empty p95 = %v", got)
	}
	if got := SlowSampleThreshold(200, 0.95); got != 11 {
		t.Errorf("threshold(200) = %d want 11", got)
	}
}

func TestPhaseOffsetStable(t *testing.T) {
	p := NewDefaultPacer()
	a := p.PhaseOffset("alice")
	if a != p.PhaseOffset("alice") {
		t.Error("phase offset not stable")
	}
	if a < 0 || a >= 1 {
		t.Errorf("phase offset out of range: %v", a)
	}
}

func TestReserveSlots(t *testing.T) {
	p := frozenPacer(DefaultPolicy())
	if d := p.Reserve("api"); d != 0 {
		t.Errorf("first reserve = %v, want 0 (no predecessor)", d)
	}
	d1 := p.Reserve("api")
	d2 := p.Reserve("api")
	if d1 <= 0 || d2 <= d1 {
		t.Errorf("reserve delays not increasing: %v %v", d1, d2)
	}
	// Different context is independent.
	if d := p.Reserve("other"); d != 0 {
		t.Errorf("first reserve on new context = %v, want 0", d)
	}
}

func TestRetryDelay(t *testing.T) {
	p := frozenPacer(DefaultPolicy())
	h := http.Header{}
	h.Set("Retry-After", "120")
	if d := p.RetryDelay(429, h, 0); d != 120 {
		t.Errorf("retry-after delay = %v, want 120", d)
	}
	if cd := p.CooldownRemaining(); cd <= 0 {
		t.Errorf("cooldown not set after Retry-After: %v", cd)
	}
	// No header: 429 floor 5 with attempt 0 ceiling max(1,5)=5 → exactly 5 (adaptive 1).
	p2 := frozenPacer(DefaultPolicy())
	if d := p2.RetryDelay(429, nil, 0); d != 5 {
		t.Errorf("429 attempt0 delay = %v, want 5", d)
	}
	p3 := frozenPacer(DefaultPolicy())
	if d := p3.RetryDelay(403, nil, 0); d != 30 {
		t.Errorf("403 attempt0 delay = %v, want 30", d)
	}
	// Garbage header falls back to bounded backoff.
	p4 := frozenPacer(DefaultPolicy())
	h2 := http.Header{}
	h2.Set("Retry-After", "not-a-date")
	d := p4.RetryDelay(500, h2, 2)
	if d < 5 || d > 8*1.0+5 {
		t.Errorf("garbage retry-after fallback delay = %v out of range", d)
	}
}

func TestRecordOutcomeAIMD(t *testing.T) {
	p := frozenPacer(DefaultPolicy())
	p.RecordOutcome("api", 403, 100, nil)
	if f := p.AdaptiveFactor(); f != 1.5 {
		t.Fatalf("after 403 adaptive = %v, want 1.5", f)
	}
	p.RecordOutcome("api", 200, 100, nil)
	if f := p.AdaptiveFactor(); f != 1.5 {
		t.Fatalf("after 1 clean adaptive = %v, want 1.5 (no recovery yet)", f)
	}
	p.RecordOutcome("api", 200, 100, nil)
	if f := p.AdaptiveFactor(); f != 1.45 {
		t.Errorf("after 2 clean adaptive = %v, want 1.45", f)
	}
	// Slow p95 transition charged once: many slow responses should not
	// compound beyond a single 1.5x per slow-state entry.
	p2 := frozenPacer(DefaultPolicy())
	for i := 0; i < 40; i++ {
		p2.RecordOutcome("api", 200, 6000, nil)
	}
	if f := p2.AdaptiveFactor(); f > 2.25 {
		t.Errorf("slow-p95 adaptive compounded: %v (want <= 2.25 after one entry + recoveries settle)", f)
	}
}

func TestNextDelayUniformDeterministic(t *testing.T) {
	policy := DefaultPolicy()
	policy.JitterProfile = "uniform"
	policy.JitterCV = 0
	p := frozenPacer(policy)
	// cv=0 → uniform(base,base)=base, clamped [3,25], adaptive 1.
	if d := p.NextDelay(10, "api"); d != 10 {
		t.Errorf("uniform delay = %v, want 10", d)
	}
	// Disabled policy returns the base untouched.
	policy2 := DefaultPolicy()
	policy2.Enabled = false
	p2 := frozenPacer(policy2)
	if d := p2.NextDelay(7, "api"); d != 7 {
		t.Errorf("disabled delay = %v, want 7", d)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	if v, ok := RetryAfterSeconds("45", 1000); !ok || v != 45 {
		t.Errorf("delta = %v %v", v, ok)
	}
	if v, ok := RetryAfterSeconds("Wed, 21 Oct 2015 07:28:00 GMT", 1445412420); !ok || v != 60 {
		// 07:27:00 epoch 1445412420 → +60s.
		if ok && v == 60 {
			// pass
		} else {
			t.Errorf("http date = %v %v", v, ok)
		}
	}
	if _, ok := RetryAfterSeconds("garbage!!", 1000); ok {
		t.Error("garbage should not parse")
	}
	if _, ok := RetryAfterSeconds(true, 1000); ok {
		t.Error("bool should not parse")
	}
}
