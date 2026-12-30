package recordings

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func mustFFmpeg(t *testing.T) string {
	t.Helper()
	ffmpeg, err := osexec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available on PATH")
	}
	return ffmpeg
}

// makeMP4 generates a real 2s 320x240@30 MP4 with faststart via ffmpeg lavfi.
func makeMP4(t *testing.T, ffmpeg, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(ffmpeg,
		"-y", "-loglevel", "error",
		"-f", "lavfi", "-i", "color=c=black:s=320x240:r=30",
		"-t", "2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-movflags", "+faststart", path)
	cmd.SysProcAttr = noWindowAttrs()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating test mp4: %v\n%s", err, out)
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Fatalf("test mp4 missing/empty: %v", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newTestLibrary builds a Library over a fresh output TempDir with the
// legacy app-root isolated to another empty TempDir.
func newTestLibrary(t *testing.T) (*Library, string, string) {
	t.Helper()
	out := t.TempDir()
	root := t.TempDir()
	lib := New(func() string { return out }, "ffmpeg")
	lib.appRootOverride = root
	return lib, out, root
}

func TestListFindsAndExcludes(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, root := newTestLibrary(t)

	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)
	// Sidecars Python surfaces: .json verbatim, .jpg presence -> thumbnail URL.
	writeFile(t, filepath.Join(out, "creator1", "rec.json"),
		`{"username":"bob","nickname":"Bob","title":"Hi","file":"rec.mp4","duration":2}`)
	writeFile(t, filepath.Join(out, "creator1", "rec.jpg"), "not-a-real-jpeg")

	// Flat legacy app-root recording + a nested one that must NOT be found
	// (state.py:3878 flat glob for ROOT).
	legacy := filepath.Join(root, "legacy.mp4")
	writeFile(t, legacy, "legacy-bytes")
	writeFile(t, filepath.Join(root, "sub", "deep.mp4"), "deep-bytes")

	// Exclusions.
	writeFile(t, filepath.Join(out, "creator1", "half.mp4.partial"), "x")
	writeFile(t, filepath.Join(out, "creator1", "half2.partial.mp4"), "x")
	writeFile(t, filepath.Join(out, "creator1", "clip.tmp.mp4"), "x")
	writeFile(t, filepath.Join(out, "creator1", "clip.scrub-v4.mp4"), "x")
	writeFile(t, filepath.Join(out, "creator1", "clip.scrub-v3.mp4"), "x")
	writeFile(t, filepath.Join(out, "creator1", "clip.scrub-v2.mp4"), "x")
	writeFile(t, filepath.Join(out, "creator1", "clip.scrub.mp4"), "x")
	gone := filepath.Join(out, "creator1", "gone.mp4")
	writeFile(t, gone, "x")
	writeFile(t, gone+PendingDeleteMarkerSuffix, "123\n")

	// Deterministic sort: rec newest, legacy oldest (mtime desc, state.py:3912).
	now := time.Now()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(legacy, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(rec, now, now); err != nil {
		t.Fatal(err)
	}

	entries := lib.List()
	if len(entries) != 2 {
		t.Fatalf("List() = %d entries, want 2 (rec + legacy): %+v", len(entries), entries)
	}
	if entries[0].Path != rec || entries[1].Path != legacy {
		t.Fatalf("order = [%s %s], want [rec legacy] by mtime desc", entries[0].Path, entries[1].Path)
	}

	e := entries[0]
	if e.Name != "rec.mp4" || e.Status != "completed" || e.Extension != ".mp4" || !e.Faststart {
		t.Fatalf("entry shape wrong: %+v", e)
	}
	if st, _ := os.Stat(rec); e.Size != st.Size() {
		t.Fatalf("size = %d, want %d", e.Size, st.Size())
	}
	if e.MTime <= 0 {
		t.Fatalf("mtime = %v, want epoch seconds > 0", e.MTime)
	}
	var meta map[string]any
	if err := json.Unmarshal(e.Metadata, &meta); err != nil {
		t.Fatalf("metadata not JSON: %v (%s)", err, e.Metadata)
	}
	if meta["username"] != "bob" || meta["nickname"] != "Bob" || meta["file"] != "rec.mp4" {
		t.Fatalf("metadata = %v", meta)
	}
	const thumbPrefix = "/api/recordings/thumb?path="
	if !strings.HasPrefix(e.Thumbnail, thumbPrefix) {
		t.Fatalf("thumbnail = %q, want prefix %q", e.Thumbnail, thumbPrefix)
	}
	if decoded, err := url.QueryUnescape(strings.TrimPrefix(e.Thumbnail, thumbPrefix)); err != nil || decoded != rec {
		t.Fatalf("thumbnail path round-trip = %q err=%v, want %q", decoded, err, rec)
	}
	// No .jpg beside legacy -> empty thumbnail; no .json -> {} metadata.
	if entries[1].Thumbnail != "" || string(entries[1].Metadata) != "{}" {
		t.Fatalf("legacy entry = %+v", entries[1])
	}

	// Exact JSON keys of an Entry (state.py:3893-3907).
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	want := []string{"name", "path", "size", "mtime", "status", "extension", "faststart", "metadata", "thumbnail"}
	if len(keys) != len(want) {
		t.Fatalf("JSON keys = %v, want exactly %v", keys, want)
	}
	for _, k := range want {
		if _, ok := keys[k]; !ok {
			t.Fatalf("missing JSON key %q in %s", k, raw)
		}
	}
}

func TestListEmptyNonNil(t *testing.T) {
	lib, _, _ := newTestLibrary(t)
	entries := lib.List()
	if entries == nil || len(entries) != 0 {
		t.Fatalf("List() = %#v, want non-nil empty (marshals to [])", entries)
	}
	if raw, _ := json.Marshal(entries); string(raw) != "[]" {
		t.Fatalf("empty list marshals to %s, want []", raw)
	}
}

func TestSafePath(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, root := newTestLibrary(t)

	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	if got, ok := lib.SafePath(rec, true); !ok || got != rec {
		t.Fatalf("inside existing: got %q ok=%v, want %q true", got, ok, rec)
	}
	// Relative escape and absolute outside are rejected.
	if _, ok := lib.SafePath(filepath.Join(out, "creator1", "..", "..", "escape.mp4"), false); ok {
		t.Fatal("../escape.mp4 accepted")
	}
	if _, ok := lib.SafePath("../escape.mp4", false); ok {
		t.Fatal("relative ../escape.mp4 accepted")
	}
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	writeFile(t, outside, "x")
	if _, ok := lib.SafePath(outside, true); ok {
		t.Fatal("absolute outside path accepted")
	}
	// Symlink inside pointing outside rejected (when permitted).
	link := filepath.Join(out, "creator1", "link.mp4")
	if err := os.Symlink(outside, link); err != nil {
		t.Logf("symlink creation not permitted, skipping symlink subcheck: %v", err)
	} else if _, ok := lib.SafePath(link, true); ok {
		t.Fatal("symlink to outside accepted")
	}
	// Junction dir inside pointing outside: canonical path escapes (state.py:3941).
	if runtime.GOOS == "windows" {
		outsideDir := t.TempDir()
		writeFile(t, filepath.Join(outsideDir, "evil.mp4"), "x")
		jdir := filepath.Join(out, "creator1", "jdir")
		mklink := osexec.Command("cmd", "/c", "mklink", "/J", jdir, outsideDir)
		mklink.SysProcAttr = noWindowAttrs()
		if outb, err := mklink.CombinedOutput(); err != nil {
			t.Logf("junction creation failed, skipping: %v\n%s", err, outb)
		} else if _, ok := lib.SafePath(filepath.Join(jdir, "evil.mp4"), true); ok {
			t.Fatal("junction escape accepted")
		}
	}
	// mustExist semantics (state.py:3953): missing inside + false accepted.
	missing := filepath.Join(out, "creator1", "missing.mp4")
	if got, ok := lib.SafePath(missing, false); !ok || got != missing {
		t.Fatalf("missing inside mustExist=false: got %q ok=%v", got, ok)
	}
	if _, ok := lib.SafePath(missing, true); ok {
		t.Fatal("missing inside mustExist=true accepted")
	}
	// Existing directory inside is not a regular file.
	dir := filepath.Join(out, "creator1", "adir.mp4")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := lib.SafePath(dir, false); ok {
		t.Fatal("directory accepted as recording path")
	}
	// Legacy app-root: .mp4 directly in root ok, other files rejected.
	legacy := filepath.Join(root, "legacy.mp4")
	writeFile(t, legacy, "x")
	if _, ok := lib.SafePath(legacy, true); !ok {
		t.Fatal("legacy app-root mp4 rejected")
	}
	writeFile(t, filepath.Join(root, "notes.txt"), "x")
	if _, ok := lib.SafePath(filepath.Join(root, "notes.txt"), false); ok {
		t.Fatal("app-root non-mp4 accepted")
	}
	// Pending-delete: rejected while marked, accepted after clear.
	pend := filepath.Join(out, "creator1", "pend.mp4")
	writeFile(t, pend, "x")
	if err := lib.MarkPendingDelete(pend); err != nil {
		t.Fatalf("MarkPendingDelete: %v", err)
	}
	if !lib.IsPendingDelete(pend) || !IsPendingDeletePath(pend) {
		t.Fatal("IsPendingDelete false after mark")
	}
	if _, err := os.Stat(PendingDeleteMarker(pend)); err != nil {
		t.Fatalf("marker not written: %v", err)
	}
	if _, ok := lib.SafePath(pend, true); ok {
		t.Fatal("pending-delete path accepted by SafePath")
	}
	if err := lib.ClearPendingDelete(pend); err != nil {
		t.Fatalf("ClearPendingDelete: %v", err)
	}
	if lib.IsPendingDelete(pend) {
		t.Fatal("still pending after clear")
	}
	if _, ok := lib.SafePath(pend, true); !ok {
		t.Fatal("cleared path rejected by SafePath")
	}
}

func TestMetadata(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	if _, err := osexec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available on PATH")
	}
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	m := lib.Metadata(rec)
	if m.Duration < 1.5 || m.Duration > 2.5 {
		t.Fatalf("duration = %v, want ~2.0 (±0.5)", m.Duration)
	}
	if m.Width != 320 || m.Height != 240 {
		t.Fatalf("size = %dx%d, want 320x240", m.Width, m.Height)
	}
	if m.FPS <= 0 {
		t.Fatalf("fps = %v, want > 0", m.FPS)
	}
	if m.Frames <= 0 {
		t.Fatalf("frames = %d, want > 0", m.Frames)
	}
	raw, _ := json.Marshal(m)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"duration", "fps", "frames", "width", "height", "start_time"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("metadata JSON missing %q: %s", k, raw)
		}
	}
	// Pending-delete: defaults without probing (state.py:3488).
	if err := lib.MarkPendingDelete(rec); err != nil {
		t.Fatal(err)
	}
	if d := lib.Metadata(rec); d.Duration != 0 || d.FPS != 30 || d.Width != 0 {
		t.Fatalf("pending-delete metadata = %+v, want zero/fps-30 defaults", d)
	}
}

func TestThumbnailJPEG(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	body, ok := lib.ThumbnailJPEG(rec)
	if !ok {
		t.Fatal("ThumbnailJPEG not ok for fresh recording")
	}
	if len(body) < 3 || body[0] != 0xFF || body[1] != 0xD8 || body[2] != 0xFF {
		t.Fatalf("not JPEG magic: % x...", body[:min(8, len(body))])
	}
	cached := filepath.Join(out, "creator1", CompanionDir, "rec.jpg")
	if st, err := os.Stat(cached); err != nil || st.Size() == 0 {
		t.Fatalf("cached thumbnail missing: %v", err)
	}
	body2, ok := lib.ThumbnailJPEG(rec)
	if !ok || string(body2) != string(body) {
		t.Fatal("second ThumbnailJPEG (cached) mismatch")
	}
	if _, ok := lib.ThumbnailJPEG(filepath.Join(out, "creator1", "nope.mp4")); ok {
		t.Fatal("ThumbnailJPEG ok for missing recording")
	}
}

func TestScrubProxy(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeMP4(t, ffmpeg, rec)

	proxy := ScrubProxyPath(rec)
	if filepath.Base(proxy) != "rec.scrub-v4.mp4" {
		t.Fatalf("ScrubProxyPath = %q", proxy)
	}
	if src, ok := ScrubProxySource(proxy); !ok || src != rec {
		t.Fatalf("ScrubProxySource = %q,%v want %q", src, ok, rec)
	}
	// A v2 proxy from an older build is ignored: its timeline was shifted from
	// the recording's, so it must never be served again.
	writeFile(t, filepath.Join(out, "creator1", "rec.scrub-v2.mp4"), "stale-v2")
	if lib.ScrubProxyReady(rec) {
		t.Fatal("ready before generation (or stale v2 proxy accepted)")
	}
	ctx := context.Background()
	if err := lib.EnsureScrubProxy(ctx, rec); err != nil {
		t.Fatalf("EnsureScrubProxy: %v", err)
	}
	st, err := os.Stat(proxy)
	if err != nil || st.Size() <= 1024 {
		t.Fatalf("proxy missing/small after ensure: %v size=%v", err, st)
	}
	if !lib.ScrubProxyReady(rec) {
		t.Fatal("not ready after generation")
	}
	// Already ready -> no-op (mtime untouched).
	before := st.ModTime()
	if err := lib.EnsureScrubProxy(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.Stat(proxy); !after.ModTime().Equal(before) {
		t.Fatal("ready proxy regenerated (mtime changed)")
	}
	// Stale proxy (older than recording) regenerates and replaces.
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(proxy, old, old); err != nil {
		t.Fatal(err)
	}
	if lib.ScrubProxyReady(rec) {
		t.Fatal("stale proxy reported ready")
	}
	if err := lib.EnsureScrubProxy(ctx, rec); err != nil {
		t.Fatalf("regenerate stale: %v", err)
	}
	if !lib.ScrubProxyReady(rec) {
		t.Fatal("not ready after stale regeneration")
	}
	// Unsafe/missing recording errors.
	if err := lib.EnsureScrubProxy(ctx, filepath.Join(out, "missing.mp4")); err == nil {
		t.Fatal("EnsureScrubProxy on missing recording returned nil")
	}
}

func TestSidecarRoundTripAndPaths(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	writeFile(t, rec, "x")

	s := Sidecar{Username: "bob", Nickname: "Bob", Title: "T & T", RoomID: "123",
		Viewers: 42, Likes: 7, RecordedAt: 1700000000, Duration: 2, Bytes: 99, File: "rec.mp4"}
	if err := WriteSidecar(rec, s); err != nil {
		t.Fatalf("WriteSidecar: %v", err)
	}
	if got := ReadSidecar(rec); got != s {
		t.Fatalf("ReadSidecar = %+v, want %+v", got, s)
	}
	// Python ensure_ascii=False: '&' stays literal in the file.
	raw, _ := os.ReadFile(filepath.Join(out, "creator1", CompanionDir, "rec.json"))
	if !strings.Contains(string(raw), "T & T") {
		t.Fatalf("sidecar JSON escapes HTML: %s", raw)
	}

	// SidecarPaths gating (state.py:603-613).
	good := SidecarPaths(rec, &s)
	if len(good) != 17 || good[0] != withExt(rec, ".json") || good[1] != withExt(rec, ".jpg") {
		t.Fatalf("validated SidecarPaths = %v", good)
	}
	other := s
	other.File = "other.mp4"
	if gated := SidecarPaths(rec, &other); len(gated) != 15 {
		t.Fatalf("mismatched sidecar SidecarPaths = %v, want 15: media caches and CompanionDir", gated)
	}
	if legacy := SidecarPaths(rec, nil); len(legacy) != 17 {
		t.Fatalf("nil-sidecar SidecarPaths = %v, want 17 (legacy behavior)", legacy)
	}
	_ = lib
}
