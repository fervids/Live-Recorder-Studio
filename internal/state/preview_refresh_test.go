package state

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func seedStalePreview(s *State, name string) []tiktok.Stream {
	cached := []tiktok.Stream{{Label: "SD", URL: "https://cdn.example/old.flv", Format: "flv"}}
	s.mu.Lock()
	acc := s.accounts[previewKey(name)]
	acc.Streams = cached
	acc.Live = true
	acc.LastChecked = time.Now().Add(-10 * time.Minute).Unix()
	s.mu.Unlock()
	return cached
}

func freshPreview(url string) liveinfo.Info {
	return liveinfo.Info{
		IsLive:   true,
		Username: "alice",
		Streams:  []tiktok.Stream{{Label: "HD", URL: url, Format: "flv"}},
	}
}

func TestPreviewRefreshSingleFlightAndCooldown(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")
	seedStalePreview(s, "alice")
	c := s.previewRefresher()
	c.minGlobalGap = 5 * time.Millisecond

	var calls atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	s.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		calls.Add(1)
		once.Do(func() { close(entered) })
		<-release
		return freshPreview("https://cdn.example/fresh.flv")
	})
	t.Cleanup(func() { s.SetPreviewResolverForTest(nil) })

	const waiters = 12
	var wg sync.WaitGroup
	results := make([]PreviewRefreshResult, waiters)
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = s.RefreshPreviewStreams(context.Background(), "alice", false)
		}(i)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("resolver never started")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent refreshes issued %d resolver calls, want 1 (single-flight)", got)
	}
	close(release)
	wg.Wait()

	refreshedCount := 0
	for i, r := range results {
		// Callers that arrive after the single-flight completes see the fresh
		// cached URLs with no refresh needed; both are valid coalescing.
		if r.Err != nil || len(r.Streams) != 1 || r.Streams[0].URL != "https://cdn.example/fresh.flv" {
			t.Errorf("waiter %d got %+v", i, r)
		}
		if r.Refreshed {
			refreshedCount++
		}
	}
	if refreshedCount == 0 {
		t.Error("no waiter was marked as refreshed")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("resolver calls = %d, want 1", got)
	}

	// A fresh force request must be held back by the per-account cooldown.
	again := s.RefreshPreviewStreams(context.Background(), "alice", true)
	if !errors.Is(again.Err, ErrPreviewRefreshCooldown) || again.RetryAfter <= 0 {
		t.Errorf("force refresh during cooldown = %+v", again)
	}
	if len(again.Streams) != 1 || again.Streams[0].URL != "https://cdn.example/fresh.flv" {
		t.Errorf("cooldown did not return cached/fresh streams: %+v", again.Streams)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("resolver calls after cooldown = %d, want 1", got)
	}
}

func TestPreviewRefreshLeaderDisconnectDoesNotCancelSharedRefresh(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")
	seedStalePreview(s, "alice")
	c := s.previewRefresher()
	c.minGlobalGap = 5 * time.Millisecond

	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	s.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		calls.Add(1)
		close(entered)
		<-release
		return freshPreview("https://cdn.example/fresh.flv")
	})
	t.Cleanup(func() { s.SetPreviewResolverForTest(nil) })

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan PreviewRefreshResult, 1)
	go func() { leaderDone <- s.RefreshPreviewStreams(leaderCtx, "alice", true) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("resolver never started")
	}
	// The HTTP client that led the refresh goes away mid-resolve. A waiter
	// (another tile) must still receive the shared result.
	cancelLeader()
	waiterDone := make(chan PreviewRefreshResult, 1)
	go func() { waiterDone <- s.RefreshPreviewStreams(context.Background(), "alice", false) }()
	// Give the waiter time to join the in-flight call before the detached
	// resolver completes, so this exercises the shared-result path.
	time.Sleep(50 * time.Millisecond)
	close(release)

	select {
	case res := <-waiterDone:
		// The waiter either received the broadcast result (Refreshed=true) or
		// arrived just after completion and read the fresh cache. Both must
		// yield the fresh URL and no error.
		if res.Err != nil || len(res.Streams) != 1 ||
			res.Streams[0].URL != "https://cdn.example/fresh.flv" {
			t.Errorf("waiter result = %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not finish")
	}
	select {
	case <-leaderDone:
	case <-time.After(3 * time.Second):
		t.Fatal("leader did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("resolver calls = %d, want 1", got)
	}
	streams, _, _, _ := s.PreviewAccount("alice")
	if len(streams) != 1 || streams[0].URL != "https://cdn.example/fresh.flv" {
		t.Errorf("state not updated by detached refresh: %+v", streams)
	}
}

func TestPreviewRefreshGlobalConcurrencyCap(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	c := s.previewRefresher()
	c.minGlobalGap = 5 * time.Millisecond

	var inFlight, maxInFlight, total atomic.Int32
	s.SetPreviewResolverForTest(func(_ context.Context, username, _ string, _ *int64) liveinfo.Info {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		total.Add(1)
		time.Sleep(15 * time.Millisecond)
		inFlight.Add(-1)
		return liveinfo.Info{
			IsLive:   true,
			Username: username,
			Streams:  []tiktok.Stream{{Label: "HD", URL: "https://cdn.example/" + username + ".flv", Format: "flv"}},
		}
	})
	t.Cleanup(func() { s.SetPreviewResolverForTest(nil) })

	const accounts = 6
	var wg sync.WaitGroup
	results := make([]PreviewRefreshResult, accounts)
	for i := 0; i < accounts; i++ {
		name := string(rune('a' + i))
		s.AddAccount(name)
		seedStalePreview(s, name)
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			results[i] = s.RefreshPreviewStreams(context.Background(), name, false)
		}(i, name)
	}
	wg.Wait()
	if got := maxInFlight.Load(); got > previewRefreshMaxConcurrent {
		t.Errorf("max concurrent refreshes = %d, want <= %d", got, previewRefreshMaxConcurrent)
	}
	if got := total.Load(); got != accounts {
		t.Errorf("resolver calls = %d, want %d", got, accounts)
	}
	for i, r := range results {
		if !r.Refreshed || r.Err != nil {
			t.Errorf("account %d refresh failed: %+v", i, r)
		}
	}
}

func TestPreviewRefreshFailureFallbackAndSharedThrottle(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.AddAccount("bob")
	cached := seedStalePreview(s, "alice")
	seedStalePreview(s, "bob")

	s.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		return liveinfo.Info{IsUnknown: true, Error: "HTTP 429 rate limit exceeded"}
	})
	t.Cleanup(func() { s.SetPreviewResolverForTest(nil) })

	res := s.RefreshPreviewStreams(context.Background(), "alice", true)
	if !errors.Is(res.Err, ErrPreviewRefreshUnavailable) || !res.Throttled || res.RetryAfter <= 0 {
		t.Fatalf("throttled refresh = %+v", res)
	}
	if len(res.Streams) != 1 || res.Streams[0].URL != cached[0].URL {
		t.Errorf("fallback did not keep cached stream: %+v", res.Streams)
	}
	if pacing.GlobalGuard().Remaining() <= 0 {
		t.Error("shared throttle guard was not updated by 429")
	}

	// Another account must be held back by the process-wide guard.
	other := s.RefreshPreviewStreams(context.Background(), "bob", true)
	if !other.Throttled || !errors.Is(other.Err, ErrPreviewRefreshThrottled) {
		t.Errorf("second account refresh = %+v, want throttled", other)
	}
	if len(other.Streams) != 1 || other.Streams[0].URL != "https://cdn.example/old.flv" {
		t.Errorf("throttled account lost cached stream: %+v", other.Streams)
	}
}

func TestNotePreviewUpstreamFailureCooldown(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")

	cooldown := s.NotePreviewUpstreamFailure("alice", 429, 2*time.Second, false)
	if cooldown < 1500*time.Millisecond || cooldown > 2500*time.Millisecond {
		t.Errorf("cooldown = %v, want ~2s (jittered)", cooldown)
	}
	if rem := s.PreviewMediaCooldownRemaining("alice"); rem < time.Second {
		t.Errorf("media cooldown remaining = %v", rem)
	}
	if !s.PreviewNeedsRefresh("alice", false) {
		t.Error("upstream failure did not mark cache as needing refresh")
	}
	if pacing.GlobalGuard().Remaining() <= 0 {
		t.Error("429 did not feed the shared throttle guard")
	}
}

func TestNotePreviewChallengeFeedsStrongGuardCooldown(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")

	s.NotePreviewUpstreamFailure("alice", 200, 0, true)
	if rem := pacing.GlobalGuard().Remaining(); rem < 20*time.Second {
		t.Errorf("challenge guard cooldown = %v, want >= 20s (403-class, not short 429)", rem)
	}
}

func TestNotePreviewUpstreamFailureCoalescesTileStorm(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	s := newTestState(t, nil)
	s.AddAccount("alice")

	var last time.Duration
	const tiles = 36
	for i := 0; i < tiles; i++ {
		last = s.NotePreviewUpstreamFailure("alice", 403, 2*time.Second, false)
	}
	c := s.previewRefresher()
	c.mu.Lock()
	streak := c.failStreak["alice"]
	c.mu.Unlock()
	if streak != 1 {
		t.Errorf("36 simultaneous tile failures escalated failStreak to %d, want 1", streak)
	}
	if c.cooldownFor("alice") != PreviewRefreshCooldown {
		t.Errorf("refresh backoff = %v, want %v", c.cooldownFor("alice"), PreviewRefreshCooldown)
	}
	if last < time.Second || last > 2500*time.Millisecond {
		t.Errorf("media cooldown = %v, want ~2s", last)
	}
}
