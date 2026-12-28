package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func ffmpegPath(t *testing.T) string {
	t.Helper()
	p, err := osexec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	return p
}

func genMP4(t *testing.T, path string) {
	t.Helper()
	ffmpeg := ffmpegPath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=15:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg generate failed: %v %s", err, out)
	}
}

// newRecordingsServer builds a test server whose output_dir is a temp dir
// containing creator/clip.mp4.
func newRecordingsServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	ts, _, clip := newRecordingsServerState(t)
	return ts, clip
}

func newRecordingsServerState(t *testing.T) (*httptest.Server, *Server, string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "videos")
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	appState.ApplySettings(map[string]any{"output_dir": outDir})
	clip := filepath.Join(outDir, "creator", "TK_creator_2026.01.01_00-00-00.mp4")
	genMP4(t, clip)
	web := fstest.MapFS{"index.html": {Data: []byte("<html>ok</html>")}}
	srv := New(appState, web, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv, clip
}

func TestRecordingsListAndFileRange(t *testing.T) {
	ts, clip := newRecordingsServer(t)
	code, out, _ := call(t, ts, "GET", "/api/recordings", "")
	if code != 200 {
		t.Fatalf("list = %d %v", code, out)
	}
	recs, _ := out["recordings"].([]any)
	if len(recs) != 1 {
		t.Fatalf("recordings = %v", out["recordings"])
	}
	entry, _ := recs[0].(map[string]any)
	if entry["status"] != "completed" || entry["extension"] != ".mp4" {
		t.Errorf("entry = %v", entry)
	}
	// Metadata.
	code, meta, _ := call(t, ts, "GET", "/api/recordings/metadata?path="+clip, "")
	if code != 200 {
		t.Fatalf("metadata = %d %v", code, meta)
	}
	if dur, _ := meta["duration"].(float64); dur < 0.5 || dur > 2.5 {
		t.Errorf("duration = %v", meta["duration"])
	}
	// Range file fetch.
	req, _ := http.NewRequest("GET", ts.URL+"/api/recordings/file?path="+clip, nil)
	req.Header.Set("Range", "bytes=0-99")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || len(body) != 100 || resp.Header.Get("Content-Range") == "" {
		t.Errorf("range fetch = %d len=%d cr=%q", resp.StatusCode, len(body), resp.Header.Get("Content-Range"))
	}
	// Traversal rejected.
	code, _, _ = call(t, ts, "GET", "/api/recordings/file?path="+filepath.Join(outDir2(clip), "..", "..", "escape.mp4"), "")
	if code != 404 {
		t.Errorf("traversal = %d, want 404", code)
	}
}

func outDir2(clip string) string { return filepath.Dir(filepath.Dir(clip)) }

func TestRecordingsListMarksActive(t *testing.T) {
	ts, srv, clip := newRecordingsServerState(t)
	active := true
	srv.ActiveRecordingPaths = func() map[string]bool {
		if !active {
			return nil
		}
		return map[string]bool{resolvePathForCompare(clip): true}
	}

	code, out, _ := call(t, ts, "GET", "/api/recordings", "")
	recs, _ := out["recordings"].([]any)
	if code != 200 || len(recs) != 1 {
		t.Fatalf("active list = %d %v", code, out)
	}
	entry, _ := recs[0].(map[string]any)
	if entry["recording"] != true {
		t.Fatalf("active entry = %v, want recording=true", entry)
	}

	code, boot, _ := call(t, ts, "GET", "/api/bootstrap", "")
	bootRecs, _ := boot["recordings"].([]any)
	if code != 200 || len(bootRecs) != 1 {
		t.Fatalf("active bootstrap = %d %v", code, boot)
	}
	if bootEntry, _ := bootRecs[0].(map[string]any); bootEntry["recording"] != true {
		t.Fatalf("bootstrap entry = %v, want recording=true", bootEntry)
	}

	// Active files stay locked even if a client bypasses the UI.
	code, out, _ = call(t, ts, "POST", "/api/recordings/delete", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 409 || !strings.Contains(fmt.Sprint(out["error"]), "in progress") {
		t.Fatalf("active delete = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/recordings/optimize", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 409 {
		t.Fatalf("active optimize = %d %v", code, out)
	}

	active = false
	code, out, _ = call(t, ts, "GET", "/api/recordings", "")
	recs, _ = out["recordings"].([]any)
	if code != 200 || len(recs) != 1 {
		t.Fatalf("finished list = %d %v", code, out)
	}
	if entry, _ := recs[0].(map[string]any); entry["recording"] != nil {
		t.Fatalf("finished entry = %v, want no recording flag", entry)
	}
}

func TestScrubProxyFlow(t *testing.T) {
	ts, clip := newRecordingsServer(t)
	// Not ready initially.
	code, out, _ := call(t, ts, "GET", "/api/recordings/scrub-proxy?path="+clip, "")
	if code != 404 || out["error"] != "Smooth scrub preview is not ready" {
		t.Fatalf("pre-ready scrub = %d %v", code, out)
	}
	// POST queues generation.
	code, out, _ = call(t, ts, "POST", "/api/recordings/scrub-proxy", fmt.Sprintf(`{"path":%q}`, clip))
	if code != 202 {
		t.Fatalf("post scrub = %d %v", code, out)
	}
	token, _ := out["job"].(string)
	if token == "" {
		t.Fatalf("no job token in %v", out)
	}
	// Poll heavy-job until finished.
	deadline := time.Now().Add(90 * time.Second)
	done := false
	for time.Now().Before(deadline) {
		code, out, _ = call(t, ts, "GET", "/api/heavy-job?id="+token, "")
		if code != 200 {
			t.Fatalf("heavy-job = %d %v", code, out)
		}
		job, _ := out["job"].(map[string]any)
		if job["finished"] != nil {
			if job["ready"] != true || job["status"] != "done" {
				t.Fatalf("job finished wrong: %v", job)
			}
			done = true
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if !done {
		t.Fatal("scrub job did not finish")
	}
	// Now GET serves rangeable proxy.
	req, _ := http.NewRequest("GET", ts.URL+"/api/recordings/scrub-proxy?path="+clip, nil)
	req.Header.Set("Range", "bytes=0-49")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || len(body) != 50 {
		t.Errorf("scrub range = %d len=%d", resp.StatusCode, len(body))
	}
	// Unknown job token 404s with Python's message.
	code, out, _ = call(t, ts, "GET", "/api/heavy-job?id=nope", "")
	if code != 404 || out["error"] != "Job not found" {
		t.Errorf("unknown job = %d %v", code, out)
	}
}

func TestPreviewHandlers(t *testing.T) {
	// Server with a controllable stream source (httptest FLV server).
	flvBytes := []byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00")
	flvBytes = append(flvBytes, flvTestTag(0, []byte("abc"), 18)...)
	flvBytes = append(flvBytes, flvTestTag(40, []byte("abc"), 18)...)
	flvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/x-flv")
		_, _ = w.Write(flvBytes)
	}))
	defer flvSrv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	web := fstest.MapFS{"index.html": {Data: []byte("<html>ok</html>")}}
	srv := New(appState, web, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unknown account.
	code, out, _ := call(t, ts, "GET", "/api/preview/ghost", "")
	if code != 404 || out["error"] != "Unknown account" {
		t.Fatalf("unknown preview = %d %v", code, out)
	}
	appState.AddAccount("alice")
	// No streams yet → 409.
	code, out, _ = call(t, ts, "GET", "/api/preview/alice", "")
	if code != 409 || out["error"] != "No stream available — check the account first" {
		t.Fatalf("no-stream preview = %d %v", code, out)
	}
	appState.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: flvSrv.URL + "/x.flv", Format: "flv"},
		{Label: "HD", URL: "https://cdn.example/z.m3u8", Format: "hls"},
	})
	code, out, _ = call(t, ts, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || out["mode"] != "flv" || out["url"] != "/stream/alice?q=0" {
		t.Fatalf("preview flv = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/preview/alice?q=99", "")
	if code != 200 || out["mode"] != "hls" || out["url"] != "/hls/alice/playlist.m3u8?q=1" {
		t.Fatalf("preview clamp hls = %d %v", code, out)
	}
	// /stream/ serves the FLV bytes through the proxy.
	resp, err := ts.Client().Get(ts.URL + "/stream/alice?q=0")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(string(body), "FLV") {
		t.Errorf("stream = %d body=%q", resp.StatusCode, body[:min(len(body), 20)])
	}
	if ct := resp.Header.Get("Content-Type"); ct != "video/x-flv" {
		t.Errorf("stream ctype = %q", ct)
	}
	// HLS bad path / unknown account.
	code, out, _ = call(t, ts, "GET", "/hls/alice", "")
	if code != 400 || out["error"] != "Bad HLS path" {
		t.Errorf("bad hls path = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/hls/ghost/playlist.m3u8", "")
	if code != 404 || out["error"] != "Unknown account" {
		t.Errorf("hls unknown = %d %v", code, out)
	}
}

func flvTestTag(ts int64, data []byte, tagType byte) []byte {
	size := len(data)
	out := []byte{
		tagType,
		byte((size >> 16) & 0xff), byte((size >> 8) & 0xff), byte(size & 0xff),
		byte((ts >> 16) & 0xff), byte((ts >> 8) & 0xff), byte(ts & 0xff), byte((ts >> 24) & 0xff),
		0, 0, 0,
	}
	out = append(out, data...)
	total := 11 + size
	out = append(out, byte((total>>24)&0xff), byte((total>>16)&0xff), byte((total>>8)&0xff), byte(total&0xff))
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
