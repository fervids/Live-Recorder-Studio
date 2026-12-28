package pacing

import (
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func guardWithClock(now *time.Time, seed int64) *Guard {
	g := NewGuard()
	g.SetClockForTest(func() time.Time { return *now })
	g.rng = rand.New(rand.NewSource(seed))
	return g
}

func TestGuardSharedCooldownAcrossPacers(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard := guardWithClock(&now, 7)
	defer ResetGlobalGuardForTest()

	p1 := frozenPacer(DefaultPolicy())
	p2 := frozenPacer(DefaultPolicy())
	p1.SetGuardForTest(guard)
	p2.SetGuardForTest(guard)

	if got := p2.ClaimGuardDelay(); got != 0 {
		t.Fatalf("clean pacer guard delay = %v, want 0", got)
	}
	p1.RecordOutcome("api", 429, 100, nil)
	if got := p1.AdaptiveFactor(); got != 1.5 {
		t.Errorf("429 adaptive = %v, want 1.5", got)
	}
	rem := guard.Remaining()
	if rem < 5*time.Second || rem > 12*time.Second {
		t.Fatalf("shared 429 cooldown = %v, want ~5-12s", rem)
	}
	// The second, unrelated pacer must see the same cooldown.
	claim := p2.ClaimGuardDelay()
	if claim < rem.Seconds() {
		t.Errorf("other pacer claim = %v, want >= shared cooldown %v", claim, rem)
	}
	// Local cooldown of the throttled pacer overlaps the guard; taking max
	// (as Client.Pause does) must not double the wait.
	local := p1.Reserve("api")
	if local > (rem + 2*time.Second).Seconds() {
		t.Errorf("local + shared overlap doubled: local=%v shared=%v", local, rem)
	}
}

func TestGuardConcurrentClaimsStaggered(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard := guardWithClock(&now, 11)
	h := http.Header{}
	h.Set("Retry-After", "10")
	guard.ReportThrottle(http.StatusTooManyRequests, h, true, 1800, 1.0)
	base := guard.Remaining()
	if base < 9*time.Second {
		t.Fatalf("cooldown = %v, want >= 9s", base)
	}

	const callers = 24
	delays := make([]time.Duration, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			delays[idx] = guard.ClaimDelay()
		}(i)
	}
	wg.Wait()

	minDelay, maxDelay := time.Duration(1<<63-1), time.Duration(0)
	seen := map[time.Duration]bool{}
	for _, d := range delays {
		if d < base {
			t.Errorf("claim %v released before cooldown %v", d, base)
		}
		if d < minDelay {
			minDelay = d
		}
		if d > maxDelay {
			maxDelay = d
		}
		seen[d] = true
	}
	if maxDelay-minDelay < 500*time.Millisecond {
		t.Errorf("no stagger: spread = %v across %d callers", maxDelay-minDelay, callers)
	}
	if len(seen) < callers/2 {
		t.Errorf("too many identical release times: %d distinct out of %d", len(seen), callers)
	}
}

func TestGuardRetryAfterDeltaAndDate(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	guard := guardWithClock(&now, 3)

	h := http.Header{}
	h.Set("Retry-After", "45")
	rem := guard.ReportThrottle(http.StatusTooManyRequests, h, true, 1800, 1.0)
	if rem < 45*time.Second || rem > 46*time.Second {
		t.Errorf("delta Retry-After cooldown = %v, want >= 45s", rem)
	}

	guard.Reset()
	h.Set("Retry-After", time.Date(2026, 1, 2, 3, 5, 10, 0, time.UTC).Format(http.TimeFormat))
	rem = guard.ReportThrottle(http.StatusTooManyRequests, h, true, 1800, 1.0)
	if rem < 65*time.Second || rem > 66*time.Second {
		t.Errorf("http-date Retry-After cooldown = %v, want >= 65s", rem)
	}

	guard.Reset()
	h.Set("Retry-After", "99999")
	rem = guard.ReportThrottle(http.StatusServiceUnavailable, h, true, 1800, 1.0)
	if rem > 1800*time.Second {
		t.Errorf("Retry-After not capped: %v", rem)
	}
	// RespectRetryAfter=false ignores the header.
	guard.Reset()
	rem = guard.ReportThrottle(http.StatusTooManyRequests, h, false, 1800, 1.0)
	if rem > 30*time.Second {
		t.Errorf("disabled Retry-After still honoured header: %v", rem)
	}
}

func TestGuardExponentialBackoffAndCleanRecovery(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard := guardWithClock(&now, 5)

	cooldowns := []time.Duration{}
	levels := []int{}
	for episode := 0; episode < 5; episode++ {
		rem := guard.ReportThrottle(http.StatusTooManyRequests, nil, true, 1800, 1.0)
		cooldowns = append(cooldowns, rem)
		levels = append(levels, guard.Level())
		now = now.Add(rem + time.Second)
	}
	for i := 1; i < len(cooldowns); i++ {
		if levels[i] != levels[i-1]+1 {
			t.Fatalf("level did not escalate at episode %d: %v", i, levels)
		}
		if cooldowns[i] <= cooldowns[i-1] {
			t.Errorf("backoff did not grow at episode %d: %v -> %v", i, cooldowns[i-1], cooldowns[i])
		}
	}
	if cooldowns[len(cooldowns)-1] > 121*time.Second {
		t.Errorf("backoff exceeded sane cap: %v", cooldowns[len(cooldowns)-1])
	}
	if guard.Level() != guardMaxLevel {
		t.Fatalf("level = %d, want cap %d", guard.Level(), guardMaxLevel)
	}
	// Clean traffic steps the escalation back down without shortening an
	// already-active cooldown.
	active := guard.Remaining()
	for i := 0; i < guardCleanRecovery; i++ {
		guard.ReportClean()
	}
	if guard.Level() != guardMaxLevel-1 {
		t.Errorf("level after clean recovery = %d, want %d", guard.Level(), guardMaxLevel-1)
	}
	if got := guard.Remaining(); got != active {
		t.Errorf("ReportClean shortened an active cooldown: %v -> %v", active, got)
	}
	for i := 0; i < guardCleanRecovery*(guardMaxLevel-1); i++ {
		guard.ReportClean()
	}
	if guard.Level() != 0 {
		t.Errorf("level after sustained clean traffic = %d, want 0", guard.Level())
	}
}

func TestIsChallengeBody(t *testing.T) {
	challenges := []string{
		"<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script>window._cf_chl_opt={}</script></body></html>",
		"<html><body>Please complete the security check. Verify you are human.</body></html>",
		"<html><body>AccessDenied / Captcha verification required</body></html>",
		"<html><body>DDOS-GUARD checking your browser</body></html>",
	}
	for _, body := range challenges {
		if !IsChallengeBody([]byte(body)) {
			t.Errorf("IsChallengeBody(%q) = false, want true", truncateForTest(body, 80))
		}
	}
	normal := []string{
		`{"status_code":0,"data":{"owner":{"display_id":"creator"}}}`,
		"<!DOCTYPE html><html><head><title>Creator | TikTok</title></head><body>" + strings.Repeat(`{"captcha":"optional","verify":true}`, 2000) + "</body></html>",
		"",
	}
	for _, body := range normal {
		if IsChallengeBody([]byte(body)) {
			t.Errorf("IsChallengeBody(%q) = true, want false", truncateForTest(body, 80))
		}
	}
}

func truncateForTest(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func TestObserveResponseChallengeThrottles(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	guard := guardWithClock(&now, 9)
	p := frozenPacer(DefaultPolicy())
	p.SetGuardForTest(guard)

	body := []byte("<!DOCTYPE html><html><head><title>Just a moment...</title></head></html>")
	delay := p.ObserveResponse("api", 200, 50, nil, body)
	if delay < 30 {
		t.Errorf("challenge 200 backoff = %v, want >= 30s (403 floor)", delay)
	}
	if p.AdaptiveFactor() != 1.5 {
		t.Errorf("adaptive after challenge = %v, want 1.5", p.AdaptiveFactor())
	}
	if p.CooldownRemaining() < 30 || guard.Remaining() < 30*time.Second {
		t.Errorf("challenge cooldown not shared: local=%v global=%v", p.CooldownRemaining(), guard.Remaining())
	}
}

func TestRecordOutcome503Throttles(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	p := frozenPacer(DefaultPolicy())
	p.SetGuardForTest(guardWithClock(&now, 2))
	p.RecordOutcome("api", 503, 100, nil)
	if p.AdaptiveFactor() != 1.5 {
		t.Errorf("503 adaptive = %v, want 1.5", p.AdaptiveFactor())
	}
	if p.Guard().Remaining() < 5*time.Second {
		t.Errorf("503 did not set shared cooldown: %v", p.Guard().Remaining())
	}
}
