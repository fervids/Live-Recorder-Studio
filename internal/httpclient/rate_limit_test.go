package httpclient

import (
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

func TestPauseLayersSharedGuardWithoutDoubleSleep(t *testing.T) {
	defer pacing.ResetGlobalGuardForTest()
	guard := pacing.NewGuard()
	p := pacing.NewDefaultPacer()
	p.SetGuardForTest(guard)
	c := NewClient("", nil, "", nil, p, 10, 30)
	defer c.Close()

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard.SetClockForTest(func() time.Time { return now })
	p.SetClockForTest(func() float64 { return 1000 })
	p.SetRNGForTest(rand.New(rand.NewSource(1)))

	// A 429 with Retry-After sets both local pacer cooldown and the shared guard.
	h := map[string][]string{"Retry-After": {"10"}}
	if d := p.RetryDelay(429, h, 0); d != 10 {
		t.Fatalf("RetryDelay = %v, want 10", d)
	}
	local := p.Reserve("api")
	if local < 10 || local > 12 {
		t.Fatalf("local reserve = %v, want ~10", local)
	}
	pause := c.Pause("api")
	if pause < 10 || pause > 14 {
		t.Errorf("Pause = %v, want ~10 (max of local and shared, not sum)", pause)
	}
	if rem := c.ThrottleRemaining(); rem < 10 || rem > 14 {
		t.Errorf("ThrottleRemaining = %v, want ~10", rem)
	}
	// Once both cooldowns expire, only the normal per-context gap remains.
	now = now.Add(20 * time.Second)
	p.SetClockForTest(func() float64 { return 1020 })
	if rem := c.ThrottleRemaining(); rem != 0 {
		t.Errorf("ThrottleRemaining after cooldown = %v, want 0", rem)
	}
	if d := c.Pause("api"); d < 0 || d > 30 {
		t.Errorf("Pause after cooldown = %v, want a normal bounded gap", d)
	}
}

func TestPauseRespectsGuardFromAnotherClient(t *testing.T) {
	defer pacing.ResetGlobalGuardForTest()
	guard := pacing.NewGuard()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard.SetClockForTest(func() time.Time { return now })

	p1 := pacing.NewDefaultPacer()
	p1.SetGuardForTest(guard)
	p2 := pacing.NewDefaultPacer()
	p2.SetGuardForTest(guard)
	c1 := NewClient("", nil, "", nil, p1, 10, 30)
	defer c1.Close()
	c2 := NewClient("", nil, "", nil, p2, 10, 30)
	defer c2.Close()

	p1.RecordOutcome("api", 429, 100, nil)
	rem := guard.Remaining().Seconds()
	pause := c2.Pause("api")
	if pause < rem || pause > rem+3 {
		t.Errorf("unthrottled client Pause = %v, want shared cooldown ~%v", pause, rem)
	}
}

func TestThrottleRemainingDoesNotConsumeGuardJitter(t *testing.T) {
	defer pacing.ResetGlobalGuardForTest()
	guard := pacing.NewGuard()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard.SetClockForTest(func() time.Time { return now })
	p := pacing.NewDefaultPacer()
	p.SetGuardForTest(guard)
	c := NewClient("", nil, "", nil, p, 10, 30)
	defer c.Close()

	h := map[string][]string{"Retry-After": {"10"}}
	guard.ReportThrottle(429, h, true, 1800, 1)
	first := c.ThrottleRemaining()
	second := c.ThrottleRemaining()
	if first != second || first != 10 {
		t.Fatalf("ThrottleRemaining = %v then %v, want raw 10s both times", first, second)
	}
}

func TestInvalidateSessionsSingleFlightAndDebounce(t *testing.T) {
	c := NewClient("", nil, "", fingerprint.DefaultProfile(), pacing.NewDefaultPacer(), 10, 30)
	defer c.Close()
	before := c.Browser()

	const callers = 12
	pointers := make([]any, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c.InvalidateSessions()
			pointers[idx] = c.Browser()
		}(i)
	}
	wg.Wait()
	first := pointers[0]
	if first == before {
		t.Error("InvalidateSessions did not rebuild transports")
	}
	for i, ptr := range pointers {
		if ptr != first {
			t.Errorf("caller %d saw a different rebuilt transport (storm)", i)
		}
	}
	c.InvalidateSessions()
	if c.Browser() != first {
		t.Error("debounced InvalidateSessions rebuilt transports again")
	}
}
