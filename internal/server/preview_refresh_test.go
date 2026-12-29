package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func newPreviewRefreshEnv(t *testing.T) (*httptest.Server, *state.State) {
	t.Helper()
	pacing.ResetGlobalGuardForTest()
	t.Cleanup(pacing.ResetGlobalGuardForTest)
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	srv := New(appState, fstest.MapFS{"index.html": {Data: []byte("ok")}}, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, appState
}

func TestPreviewHandlerRefreshesStaleURLs(t *testing.T) {
	ts, appState := newPreviewRefreshEnv(t)
	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: "https://cdn.example/old.flv", Format: "flv"},
	})
	// Mark the cached stream URLs stale and trigger the failure signal.
	appState.NotePreviewUpstreamFailure("alice", 403, 0, false)

	var calls int
	appState.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		calls++
		return liveinfo.Info{
			IsLive:   true,
			Username: "alice",
			Streams: []tiktok.Stream{
				{Label: "HD", URL: "https://cdn.example/fresh.flv", Format: "flv"},
			},
		}
	})
	t.Cleanup(func() { appState.SetPreviewResolverForTest(nil) })
	pacing.ResetGlobalGuardForTest()

	code, out, _ := call(t, ts, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || out["mode"] != "flv" || out["url"] != "/stream/alice?q=0" {
		t.Fatalf("preview = %d %v", code, out)
	}
	if calls != 1 {
		t.Fatalf("resolver calls = %d, want 1", calls)
	}
	streams, _, _, _ := appState.PreviewAccount("alice")
	if len(streams) != 1 || streams[0].URL != "https://cdn.example/fresh.flv" {
		t.Errorf("cached streams not refreshed: %+v", streams)
	}

	// A forced immediate re-request is throttled by the per-account cooldown
	// and still returns the refreshed cached URL.
	code, out, _ = call(t, ts, "GET", "/api/preview/alice?q=0&refresh=1", "")
	if code != 200 || out["url"] != "/stream/alice?q=0" || calls != 1 {
		t.Errorf("cooldown re-request = %d %v calls=%d", code, out, calls)
	}
}

func TestPreviewHandlerRefreshFailureFallback(t *testing.T) {
	ts, appState := newPreviewRefreshEnv(t)
	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: "https://cdn.example/old.flv", Format: "flv"},
	})
	appState.NotePreviewUpstreamFailure("alice", 429, 0, false)
	appState.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		return liveinfo.Info{IsUnknown: true, Error: "HTTP 429 rate limit"}
	})
	t.Cleanup(func() { appState.SetPreviewResolverForTest(nil) })
	pacing.ResetGlobalGuardForTest()

	code, out, _ := call(t, ts, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || out["url"] != "/stream/alice?q=0" {
		t.Fatalf("fallback preview = %d %v", code, out)
	}
	if pacing.GlobalGuard().Remaining() <= 0 {
		t.Error("failed refresh did not feed the shared throttle guard")
	}
	streams, _, _, _ := appState.PreviewAccount("alice")
	if len(streams) != 1 || streams[0].URL != "https://cdn.example/old.flv" {
		t.Errorf("cached stream was clobbered on refresh failure: %+v", streams)
	}
}

func TestStreamHandlerCooldownAfterUpstream403(t *testing.T) {
	ts, appState := newPreviewRefreshEnv(t)
	var upstreamCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls++
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer upstream.Close()

	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: upstream.URL + "/live.flv", Format: "flv"},
	})

	// First request hits the CDN (bounded retries), then records the failure.
	// Other tests in this package may trigger background live checks that set
	// the process-wide guard; retry only when no upstream request was made.
	var resp *http.Response
	for attempt := 0; attempt < 3; attempt++ {
		pacing.ResetGlobalGuardForTest()
		var err error
		resp, err = ts.Client().Get(ts.URL + "/stream/alice?q=0")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if upstreamCalls > 0 {
			break
		}
	}
	if upstreamCalls < 2 || upstreamCalls > 3 {
		t.Fatalf("upstream calls = %d, want bounded 2-3 retries", upstreamCalls)
	}

	// Subsequent reconnect is rejected locally with Retry-After (no CDN hit).
	resp2, err := ts.Client().Get(ts.URL + "/stream/alice?q=0")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 503 || resp2.Header.Get("Retry-After") == "" {
		t.Fatalf("cooldown response = %d Retry-After=%q", resp2.StatusCode, resp2.Header.Get("Retry-After"))
	}
	if upstreamCalls != 2 {
		t.Errorf("cooldown leaked upstream call: total=%d", upstreamCalls)
	}

	// The browser's /api/preview retry resolves a fresh URL.
	var refreshed bool
	appState.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		refreshed = true
		return liveinfo.Info{
			IsLive:   true,
			Username: "alice",
			Streams:  []tiktok.Stream{{Label: "HD", URL: "https://cdn.example/fresh.flv", Format: "flv"}},
		}
	})
	t.Cleanup(func() { appState.SetPreviewResolverForTest(nil) })
	pacing.ResetGlobalGuardForTest()
	code, out, _ := call(t, ts, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || !refreshed || out["url"] != "/stream/alice?q=0" {
		t.Errorf("refresh after failure = %d %v refreshed=%v", code, out, refreshed)
	}
	streams, _, _, _ := appState.PreviewAccount("alice")
	if len(streams) != 1 || !strings.Contains(streams[0].URL, "fresh.flv") {
		t.Errorf("fresh URL not installed: %+v", streams)
	}
}

func TestStreamHandlerReturnsErrorBeforeHeadersAndFailsOver(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	ts, appState := newPreviewRefreshEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}))
	defer upstream.Close()

	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: upstream.URL + "/bad.flv", Format: "flv"},
		{Label: "HD", URL: "https://cdn.example/good.m3u8", Format: "hls"},
	})
	var resolveCalls int
	appState.SetPreviewResolverForTest(func(context.Context, string, string, *int64) liveinfo.Info {
		resolveCalls++
		return liveinfo.Info{IsUnknown: true, Error: "unavailable"}
	})
	t.Cleanup(func() { appState.SetPreviewResolverForTest(nil) })

	resp, err := ts.Client().Get(ts.URL + "/stream/alice?q=0")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("dead upstream status = %d, want 502 (headers must wait for first byte)", resp.StatusCode)
	}

	// The next preview lookup uses the alternate cached candidate without
	// needing a successful TikTok resolve.
	code, out, _ := call(t, ts, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || out["mode"] != "hls" || out["url"] != "/hls/alice/playlist.m3u8?q=1" {
		t.Fatalf("failover preview = %d %v", code, out)
	}
	if resolveCalls != 0 {
		t.Errorf("failover spent %d TikTok resolves, want 0 (cached candidate first)", resolveCalls)
	}
}

func TestStreamHandlerTimesOutBeforeFirstByte(t *testing.T) {
	pacing.ResetGlobalGuardForTest()
	oldTimeout := previewFirstByteTimeout
	previewFirstByteTimeout = 150 * time.Millisecond
	t.Cleanup(func() { previewFirstByteTimeout = oldTimeout })

	ts, appState := newPreviewRefreshEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/x-flv")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer upstream.Close()

	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: upstream.URL + "/stall.flv", Format: "flv"},
	})
	started := time.Now()
	resp, err := ts.Client().Get(ts.URL + "/stream/alice?q=0")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("stalled upstream status = %d, want 502", resp.StatusCode)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("stalled upstream took %s, want bounded timeout", elapsed)
	}
}
