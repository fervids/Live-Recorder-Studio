package server

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func TestTrimHeavyKeyDistinguishesConcurrentTrims(t *testing.T) {
	src := filepath.Join("videos", "creator", "rec.mp4")
	base := trimHeavyKey(src, 0, 5, "precise", filepath.Join("videos", "a.mp4"), "a.mp4")
	cases := []string{
		trimHeavyKey(src, 1, 5, "precise", filepath.Join("videos", "a.mp4"), "a.mp4"),
		trimHeavyKey(src, 0, 6, "precise", filepath.Join("videos", "a.mp4"), "a.mp4"),
		trimHeavyKey(src, 0, 5, "fast", filepath.Join("videos", "a.mp4"), "a.mp4"),
		trimHeavyKey(src, 0, 5, "precise", filepath.Join("videos", "b.mp4"), "b.mp4"),
	}
	for _, key := range cases {
		if key == base {
			t.Fatalf("different trim parameters produced the same key %q", key)
		}
	}
	if again := trimHeavyKey(src, 0, 5, "precise", filepath.Join("videos", "a.mp4"), "a.mp4"); again != base {
		t.Fatalf("identical trim requests produced different keys: %q vs %q", again, base)
	}
}

func TestClaimOptimizeSharedExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rec.mp4")
	release, ok := claimOptimize(path, false)
	if !ok {
		t.Fatal("first claimOptimize failed")
	}
	if _, ok := claimOptimize(path, false); ok {
		t.Fatal("second claimOptimize succeeded while first was active")
	}
	done := make(chan bool, 1)
	go func() {
		rel, claimed := claimOptimize(path, false)
		if claimed {
			rel()
		}
		done <- claimed
	}()
	release()
	if claimed := <-done; !claimed {
		t.Fatal("claim failed after first holder released")
	}
}

func TestScrubProxyPostRejectsActiveRecording(t *testing.T) {
	ts, srv, clip := newRecordingsServerState(t)
	srv.ActiveRecordingPaths = func() map[string]bool {
		return map[string]bool{resolvePathForCompare(clip): true}
	}
	code, out, _ := call(t, ts, "POST", "/api/recordings/scrub-proxy", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 409 || !strings.Contains(fmt.Sprint(out["error"]), "in progress") {
		t.Fatalf("active scrub-proxy POST = %d %v, want 409", code, out)
	}
	// Thumbnail and filmstrip generation also refuse active rows.
	code, out, _ = call(t, ts, "GET", "/api/recordings/thumb?path="+url.QueryEscape(clip), "")
	if code != 409 {
		t.Fatalf("active thumb = %d %v, want 409", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/recordings/filmstrip?path="+url.QueryEscape(clip), "")
	if code != 409 {
		t.Fatalf("active filmstrip = %d %v, want 409", code, out)
	}
}

func TestRecordingEntriesSnapshotsActiveOnce(t *testing.T) {
	ts, srv, clip := newRecordingsServerState(t)
	var calls atomic.Int32
	srv.ActiveRecordingPaths = func() map[string]bool {
		calls.Add(1)
		return map[string]bool{resolvePathForCompare(clip): true}
	}
	code, out, _ := call(t, ts, "GET", "/api/recordings", "")
	recs, _ := out["recordings"].([]any)
	if code != 200 || len(recs) != 1 {
		t.Fatalf("list = %d %v", code, out)
	}
	if entry, _ := recs[0].(map[string]any); entry["recording"] != true {
		t.Fatalf("entry = %v, want recording=true", entry)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("ActiveRecordingPaths called %d times, want 1", n)
	}
}

func TestHLSAssetDisallowedURLReturns502(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	appState.AddAccount("alice")
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "HD", URL: "https://cdn.example/x.m3u8", Format: "hls"},
	})
	web := fstest.MapFS{"index.html": {Data: []byte("<html>ok</html>")}}
	srv := New(appState, web, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	target := "http://127.0.0.1/seg.ts"
	code, out, _ := call(t, ts, "GET", "/hls/alice/asset?q=0&u="+url.QueryEscape(target), "")
	if code != 502 {
		t.Fatalf("disallowed HLS asset = %d %v, want 502 JSON", code, out)
	}
	if _, hasErr := out["error"].(string); !hasErr {
		t.Fatalf("502 response missing error: %v", out)
	}
}
