package stream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// deterministicJitter disables random jitter for exact Retry-After assertions.
func deterministicJitter(t *testing.T) {
	t.Helper()
	orig := jitterFn
	jitterFn = func(base time.Duration) time.Duration { return base }
	t.Cleanup(func() { jitterFn = orig })
}

func TestParseRetryAfterDeltaAndDate(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	if d, ok := parseRetryAfter(h, now); ok || d != 0 {
		t.Fatalf("empty header: %v %v", d, ok)
	}
	h.Set("Retry-After", "7")
	if d, ok := parseRetryAfter(h, now); !ok || d != 7*time.Second {
		t.Fatalf("delta-seconds: %v %v", d, ok)
	}
	h.Set("Retry-After", "0.25")
	if d, ok := parseRetryAfter(h, now); !ok || d != 250*time.Millisecond {
		t.Fatalf("fractional delta: %v %v", d, ok)
	}
	h.Set("Retry-After", now.Add(12*time.Second).Format(http.TimeFormat))
	if d, ok := parseRetryAfter(h, now); !ok || d != 12*time.Second {
		t.Fatalf("HTTP-date: %v %v", d, ok)
	}
	h.Set("Retry-After", "99999")
	if d, ok := parseRetryAfter(h, now); !ok || d != maxRetryAfter {
		t.Fatalf("cap: %v %v", d, ok)
	}
	h.Set("Retry-After", "garbage")
	if _, ok := parseRetryAfter(h, now); ok {
		t.Fatal("garbage Retry-After should be ignored")
	}
}

func TestUpstream429RetryAfterBackoff(t *testing.T) {
	deterministicJitter(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n < 3 {
			w.Header().Set("Retry-After", "0.1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("slow down"))
			return
		}
		_, _ = w.Write(phase5FLVStream(1000, 1040))
	}))
	defer srv.Close()

	started := time.Now()
	var out []byte
	var done atomic.Bool
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(b []byte) error {
			out = append(out, b...)
			if len(out) >= 13+2*18 {
				done.Store(true)
			}
			return nil
		}, func() bool { return done.Load() }, nil, true)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	elapsed := time.Since(started)
	if calls.Load() != 3 {
		t.Fatalf("upstream calls = %d, want 3 (2 Retry-After retries + success)", calls.Load())
	}
	if elapsed < 190*time.Millisecond {
		t.Errorf("elapsed %v < 190ms: Retry-After was not honoured", elapsed)
	}
	phase5CheckTimestamps(t, out, []int64{1000, 1040})
}

func TestUpstream403BoundedRetryAndTypedError(t *testing.T) {
	deterministicJitter(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "0.1")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("expired token"))
	}))
	defer srv.Close()

	started := time.Now()
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func([]byte) error { return nil }, nil, nil, true)
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		t.Fatalf("err = %v (%T), want *UpstreamError", err, err)
	}
	if ue.StatusCode != 403 || !ue.Retryable || ue.Attempts != 2 || ue.RetryAfter != 100*time.Millisecond {
		t.Errorf("UpstreamError = %+v", ue)
	}
	if calls.Load() != 2 {
		t.Errorf("upstream calls = %d, want 2 (bounded)", calls.Load())
	}
	if elapsed := time.Since(started); elapsed < 90*time.Millisecond {
		t.Errorf("elapsed %v: 403 retried without backoff", elapsed)
	}
}

func TestUpstream410FailsWithoutRetry(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusGone)
	}))
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func([]byte) error { return nil }, nil, nil, true)
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 410 || ue.Retryable {
		t.Fatalf("err = %v (%+v), want non-retryable 410", err, ue)
	}
	if calls.Load() != 1 {
		t.Errorf("upstream calls = %d, want 1 (no retry for 410)", calls.Load())
	}
}

func TestFetchPlaylistRetryAfterAndUpstreamError(t *testing.T) {
	deterministicJitter(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "0.1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:1,\nseg1.ts\n"))
	}))
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	text, err := f.FetchPlaylist(context.Background(), srv.URL+"/index.m3u8", "creator", 0)
	if err != nil {
		t.Fatalf("FetchPlaylist: %v", err)
	}
	if calls.Load() != 2 || !strings.Contains(text, "/hls/creator/asset?q=0&u=") {
		t.Errorf("calls=%d text=%q", calls.Load(), text)
	}

	var errCalls atomic.Int32
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		errCalls.Add(1)
		w.Header().Set("Retry-After", "0.1")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer errSrv.Close()
	ef := newTestFetcher(errSrv.Client())
	_, err = ef.FetchPlaylist(context.Background(), errSrv.URL+"/index.m3u8", "creator", 0)
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 403 || errCalls.Load() != 2 {
		t.Fatalf("persistent 403: err=%v (%+v) calls=%d", err, ue, errCalls.Load())
	}
}

func TestPipeAsset503RetryAfterBackoff(t *testing.T) {
	deterministicJitter(t)
	allowAllForTest(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "0.1")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("segment bytes"))
	}))
	defer srv.Close()

	var out []byte
	f := newTestFetcher(srv.Client())
	err := f.PipeAsset(context.Background(), srv.URL+"/a.ts",
		func(b []byte) error { out = append(out, b...); return nil }, nil)
	if err != nil {
		t.Fatalf("PipeAsset: %v", err)
	}
	if calls.Load() != 2 || string(out) != "segment bytes" {
		t.Errorf("calls=%d out=%q", calls.Load(), string(out))
	}
}

func TestWAFChallengeBodyNotStreamed(t *testing.T) {
	deterministicJitter(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		if n == 1 {
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Please solve captcha challenge</body></html>"))
			return
		}
		w.Header().Set("Content-Type", "video/x-flv")
		_, _ = w.Write(phase5FLVStream(1000, 1040))
	}))
	defer srv.Close()

	var out []byte
	var done atomic.Bool
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(b []byte) error {
			out = append(out, b...)
			if len(out) >= 13+2*18 {
				done.Store(true)
			}
			return nil
		}, func() bool { return done.Load() }, nil, true)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if calls.Load() != 2 {
		t.Errorf("upstream calls = %d, want 2", calls.Load())
	}
	if strings.Contains(string(out), "captcha") || strings.Contains(string(out), "<html") {
		t.Errorf("WAF HTML leaked into FLV output: %q", string(out))
	}
	phase5CheckTimestamps(t, out, []int64{1000, 1040})
}

func TestPipeAssetWAFChallengeNotStreamed(t *testing.T) {
	deterministicJitter(t)
	allowAllForTest(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Retry-After", "0.05")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Please solve captcha challenge</body></html>"))
	}))
	defer srv.Close()

	var out []byte
	f := newTestFetcher(srv.Client())
	err := f.PipeAsset(context.Background(), srv.URL+"/a.ts",
		func(b []byte) error { out = append(out, b...); return nil }, nil)
	var ue *UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 200 || !ue.Retryable || ue.RetryAfter != 50*time.Millisecond {
		t.Fatalf("err = %v (%+v), want retryable UpstreamError(200, 50ms)", err, ue)
	}
	if calls.Load() != 1 {
		t.Errorf("upstream calls = %d, want 1 (fail fast to cooldown/refresh)", calls.Load())
	}
	if len(out) != 0 {
		t.Errorf("challenge HTML leaked as segment bytes: %q", string(out))
	}

	// Valid binary segments still pass through byte-for-byte.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write([]byte("segment bytes"))
	}))
	defer okSrv.Close()
	var okOut []byte
	okF := newTestFetcher(okSrv.Client())
	if err := okF.PipeAsset(context.Background(), okSrv.URL+"/a.ts",
		func(b []byte) error { okOut = append(okOut, b...); return nil }, nil); err != nil {
		t.Fatalf("PipeAsset valid: %v", err)
	}
	if string(okOut) != "segment bytes" {
		t.Errorf("output = %q, want segment bytes", string(okOut))
	}
}

func TestBackoffJitterAndCancellation(t *testing.T) {
	// Production jitter spreads otherwise identical delays.
	seen := map[time.Duration]bool{}
	for i := 0; i < 40; i++ {
		d := jitterDelay(2 * time.Second)
		if d < 1500*time.Millisecond || d > 2500*time.Millisecond {
			t.Fatalf("jitterDelay out of range: %v", d)
		}
		seen[d] = true
	}
	if len(seen) < 5 {
		t.Errorf("jitter produced only %d distinct delays; reconnect storm risk", len(seen))
	}

	// A cancelled request must leave backoff promptly with no goroutine leak.
	deterministicJitter(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()
	started := time.Now()
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(ctx, srv.URL+"/live.flv", func([]byte) error { return nil }, nil, nil, true)
	if err != nil {
		t.Fatalf("PipeFLV on cancel: %v, want nil", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Errorf("cancel took %v, want prompt exit", elapsed)
	}
}

func TestStatusBackoffHonoursRetryAfterAndCaps(t *testing.T) {
	deterministicJitter(t)
	if got := statusBackoff(429, 3*time.Second, 1); got != 3*time.Second {
		t.Errorf("Retry-After backoff = %v", got)
	}
	if got := statusBackoff(429, maxRetryAfter+time.Minute, 1); got != maxRetryAfter {
		t.Errorf("cap = %v, want %v", got, maxRetryAfter)
	}
	if statusRetryBudget(410, 0) != 0 || statusRetryBudget(429, 0) < 1 || statusRetryBudget(503, 0) < 1 {
		t.Error("unexpected status retry budgets")
	}
}
