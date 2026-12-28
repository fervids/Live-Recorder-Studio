package recordings

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// makeFLVStyleMP4 builds a recording shaped like a captured TikTok stream:
// video + audio written to FLV (integer-ms timestamps, one dropped frame) and
// remuxed like internal/ffconv.Convert. Video starts after audio, so the
// video-only scrub proxy must keep the recording's timestamps to stay aligned.
func makeFLVStyleMP4(t *testing.T, ffmpeg, mp4Path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(mp4Path), 0o755); err != nil {
		t.Fatal(err)
	}
	flvPath := strings.TrimSuffix(mp4Path, ".mp4") + ".tmp.flv"
	cmd := exec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=30000/1001:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=1",
		"-vf", "select='not(eq(mod(n,15),14))'", "-fps_mode", "vfr",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "30",
		"-c:a", "aac", "-b:a", "64k", "-f", "flv", flvPath)
	cmd.SysProcAttr = noWindowAttrs()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating test flv: %v\n%s", err, out)
	}
	conv := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-fflags", "+genpts", "-i", flvPath, "-avoid_negative_ts", "make_zero",
		"-c", "copy", "-movflags", "+faststart", mp4Path)
	conv.SysProcAttr = noWindowAttrs()
	if out, err := conv.CombinedOutput(); err != nil {
		t.Fatalf("converting test flv: %v\n%s", err, out)
	}
}

// videoFrameTimes returns the presentation timestamp of every video frame.
func videoFrameTimes(t *testing.T, ffprobe, path string) []float64 {
	t.Helper()
	cmd := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "frame=best_effort_timestamp_time",
		"-of", "csv=p=0", path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffprobe frames %s: %v", filepath.Base(path), err)
	}
	var times []float64
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "N/A" {
			continue
		}
		v, err := strconv.ParseFloat(line, 64)
		if err != nil {
			t.Fatalf("parsing ffprobe timestamp %q: %v", line, err)
		}
		times = append(times, v)
	}
	return times
}

// TestEnsureScrubProxyPreservesTimestamps locks the proxy to the recording's
// timeline. The player seeks the proxy and the full-quality video to the same
// time and swaps between them; if the proxy's timestamps drift (v2 dropped the
// recording's timeline origin and re-timed VFR frames), the same time shows a
// different frame in each element and the picture jumps on every swap.
func TestEnsureScrubProxyPreservesTimestamps(t *testing.T) {
	ffmpeg := mustFFmpeg(t)
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not available on PATH")
	}
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	makeFLVStyleMP4(t, ffmpeg, rec)

	src := videoFrameTimes(t, ffprobe, rec)
	if len(src) < 2 || src[0] < 0.005 {
		t.Fatalf("fixture should start with a non-zero video timestamp: %v", src[:min(2, len(src))])
	}
	if meta := lib.Metadata(rec); math.Abs(meta.StartTime-src[0]) > 0.001 {
		t.Fatalf("Metadata.StartTime = %.6fs, want first video frame %.6fs", meta.StartTime, src[0])
	}
	if err := lib.EnsureScrubProxy(context.Background(), rec); err != nil {
		t.Fatalf("EnsureScrubProxy: %v", err)
	}
	proxy := videoFrameTimes(t, ffprobe, ScrubProxyPath(rec))
	if len(proxy) != len(src) {
		t.Fatalf("proxy frames = %d, want %d", len(proxy), len(src))
	}
	for i := range src {
		if d := math.Abs(proxy[i] - src[i]); d > 0.001 {
			t.Fatalf("proxy frame %d at %.6fs, recording at %.6fs (diff %.6fs)", i, proxy[i], src[i], d)
		}
	}
}
