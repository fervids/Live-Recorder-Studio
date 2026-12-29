package tiktok

import (
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

// fakeGuardClock couples the shared guard's clock to API.sleep so throttle
// cooldowns advance deterministically without real-time waits.
type fakeGuardClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeGuardClock() *fakeGuardClock {
	return &fakeGuardClock{now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeGuardClock) nowFunc() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeGuardClock) advance(seconds float64) {
	c.mu.Lock()
	c.now = c.now.Add(time.Duration(seconds * float64(time.Second)))
	c.mu.Unlock()
}

func rateLimitTestAPI(t *testing.T, guard *pacing.Guard, clock *fakeGuardClock) *API {
	t.Helper()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	profile := fingerprint.NewProfile("136", "en-US", "", false, "auto", phase5Device())
	pacer := pacing.NewDefaultPacer()
	if guard != nil {
		pacer.SetGuardForTest(guard)
	}
	pacer.SetRNGForTest(rand.New(rand.NewSource(7)))
	shared := httpclient.NewClient("", nil, phase5Device(), profile, pacer, 10, 30)
	api := NewAPI(Options{SharedClient: shared, Profile: profile, Pacer: pacer})
	if clock != nil {
		api.sleepFn = clock.advance
	}
	t.Cleanup(func() { api.Close(); shared.Close() })
	return api
}

func TestGetBrowserChallengeHTMLNoBlindRetry(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script>window._cf_chl_opt={}</script></body></html>")
	}))
	defer srv.Close()

	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)

	_, err := api.getBrowser(context.Background(), srv.URL+"/@user/live", fingerprint.KindXHR, "", nil, true, true)
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError for challenge HTML", err)
	}
	if rl.Status != http.StatusForbidden {
		t.Errorf("challenge status = %d, want 403", rl.Status)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want 1 (no blind challenge retry)", got)
	}
	if guard.Remaining() < 30*time.Second {
		t.Errorf("challenge did not set shared cooldown: %v", guard.Remaining())
	}
	if api.pacer.AdaptiveFactor() != 1.5 {
		t.Errorf("adaptive after challenge = %v, want 1.5", api.pacer.AdaptiveFactor())
	}
}

func TestGetBrowser403NoBlindRetry(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "WAF blocked")
	}))
	defer srv.Close()

	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)

	_, err := api.getBrowser(context.Background(), srv.URL+"/api", fingerprint.KindXHR, "", nil, true, true)
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError for 403", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want 1 (403 is a hard block)", got)
	}
	if guard.Remaining() < 30*time.Second {
		t.Errorf("403 did not set shared cooldown: %v", guard.Remaining())
	}
}

func TestGetBrowser429HonorsRetryAfterAndRecovers(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"status_code":0,"data":{}}`)
	}))
	defer srv.Close()

	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)

	resp, err := api.getBrowser(context.Background(), srv.URL+"/api", fingerprint.KindXHR, "", nil, true, true)
	if err != nil {
		t.Fatalf("getBrowser: %v, want 429 then success", err)
	}
	if resp.Status != http.StatusOK || requests.Load() != 2 {
		t.Fatalf("resp=%d requests=%d, want 200 after one 429 retry", resp.Status, requests.Load())
	}
	if f := api.pacer.AdaptiveFactor(); f != 1.5 {
		t.Errorf("adaptive after 429+200 = %v, want 1.5 (recovery needs 2 clean)", f)
	}
	// The retry waited at least the requested Retry-After delta.
	if elapsed := clock.nowFunc().Sub(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)); elapsed < time.Second {
		t.Errorf("elapsed before retry = %v, want >= 1s Retry-After", elapsed)
	}
	// Sustained clean traffic decays the shared guard backoff level.
	level := guard.Level()
	for i := 0; i < 30; i++ {
		guard.ReportClean()
	}
	if level > 0 && guard.Level() >= level {
		t.Errorf("guard level did not recover: %d -> %d", level, guard.Level())
	}
}

func TestGetBrowserSkipsNetworkWhileGuardActive(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"status_code":0,"data":{}}`)
	}))
	defer srv.Close()

	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)
	api.sleepFn = func(float64) {} // frozen clock: cooldown never elapses
	h := http.Header{}
	h.Set("Retry-After", "60")
	guard.ReportThrottle(http.StatusTooManyRequests, h, true, 1800, 1)

	_, err := api.getBrowser(context.Background(), srv.URL+"/api", fingerprint.KindXHR, "", nil, true, true)
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError while guard active", err)
	}
	if got := requests.Load(); got != 0 {
		t.Errorf("requests during active guard = %d, want 0", got)
	}
}

func TestGetRoomIDFromUserPropagatesRateLimit(t *testing.T) {
	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)
	api.sleepFn = func(float64) {}
	h := http.Header{}
	h.Set("Retry-After", "60")
	guard.ReportThrottle(http.StatusTooManyRequests, h, true, 1800, 1)

	_, err := api.GetRoomIDFromUser(context.Background(), "alice")
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want *RateLimitedError (must not fall through to fallback lookups)", err)
	}
}

func TestGetBrowserConcurrentThrottleNoStampede(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	clock := newFakeGuardClock()
	guard := pacing.NewGuard()
	guard.SetClockForTest(clock.nowFunc)
	api := rateLimitTestAPI(t, guard, clock)
	// Freeze the guard clock while these callers are running: all 8 see the
	// same throttle episode, and retries must wait (or fail fast) rather than
	// advancing time themselves and firing into the cooldown.
	api.sleepFn = func(float64) {}

	const callers = 8
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = api.getBrowser(context.Background(), srv.URL+"/api", fingerprint.KindXHR, "", nil, true, true)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		var rl *RateLimitedError
		if !errors.As(err, &rl) {
			t.Errorf("caller %d err = %v, want *RateLimitedError", i, err)
		}
	}
	// At most one upstream request per caller; the shared guard blocks any
	// retry wave while the cooldown is active, and simultaneous observations
	// from the same episode must not amplify the shared backoff level.
	if got := requests.Load(); got > callers {
		t.Errorf("upstream requests = %d, want <= %d (no retry stampede)", got, callers)
	}
	if lvl := guard.Level(); lvl < 1 || lvl > 2 {
		t.Errorf("concurrent throttles left guard at level %d, want [1,2] (one episode)", lvl)
	}
}
