package ffconv

// Phase 5 ports from tests/test_recorder_health.py (conversion honesty),
// tests/test_recording_regressions.py (output path in _flv-named dir),
// tests/test_new_features.py + tests/test_fix_batch_r1.py (encoder args) and
// tests/test_ffmpeg_resolver.py / test_ffmpeg_launcher.py (resolution rules).

import (
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func phase5Write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func phase5MissingExe(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "definitely-not-an-ffmpeg-xyz.exe")
}

func phase5GenFLV(t *testing.T, ffmpeg, out string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := osexec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=15:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-preset", "veryfast", "-c:a", "aac", "-f", "flv", out)
	if err := cmd.Run(); err != nil {
		t.Skipf("ffmpeg FLV generation unavailable: %v", err)
	}
}

// test_recorder_health.test_failed_conversion_keeps_honestly_named_flv
// test_recording_regressions.test_failed_conversion_removes_partial_mp4
func TestPhase5ConvertFailureKeepsHonestFLVAndRemovesPartial(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "TK_creator_x_flv.mp4")
	phase5Write(t, src, "FLVDATA")
	// A stale partial output from a previous failed attempt must be removed.
	phase5Write(t, filepath.Join(dir, "TK_creator_x.mp4"), "PARTIAL")
	phase5Write(t, filepath.Join(dir, "TK_creator_x.tmp1.mp4"), "PARTIAL")

	final, ok := Convert(ConvertOptions{Output: src, FFmpegPath: phase5MissingExe(t)})
	if ok {
		t.Fatal("Convert with a missing ffmpeg binary reported success")
	}
	if !strings.HasSuffix(final, ".flv") {
		t.Errorf("final = %q, want an honest .flv capture", final)
	}
	data, err := os.ReadFile(final)
	if err != nil || string(data) != "FLVDATA" {
		t.Errorf("honest flv = %q err=%v, want the raw capture preserved", data, err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("misnamed _flv.mp4 source still exists after failed conversion")
	}
	for _, p := range []string{
		filepath.Join(dir, "TK_creator_x.mp4"),
		filepath.Join(dir, "TK_creator_x.tmp1.mp4"),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("partial output %s survived failed conversion", p)
		}
	}
}

// test_recorder_health.test_successful_conversion_deletes_raw_capture
func TestPhase5ConvertSuccessDeletesRaw(t *testing.T) {
	ffmpeg := ResolveFFmpeg("ffmpeg")
	if !FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "TK_creator_x_flv.mp4")
	phase5GenFLV(t, ffmpeg, src)

	final, ok := Convert(ConvertOptions{Output: src, FFmpegPath: ffmpeg})
	if !ok {
		t.Fatalf("Convert failed, final=%q", final)
	}
	if !strings.HasSuffix(final, ".mp4") {
		t.Errorf("final = %q, want .mp4", final)
	}
	if st, err := os.Stat(final); err != nil || st.Size() == 0 {
		t.Errorf("converted mp4 missing/empty: %v", err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("raw capture still exists after successful conversion")
	}
}

// test_recording_regressions.test_output_path_with_flv_in_directory
func TestPhase5ConvertOutputInFlvNamedDir(t *testing.T) {
	ffmpeg := ResolveFFmpeg("ffmpeg")
	if !FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	parent := filepath.Join(t.TempDir(), "archive_flv.mp4")
	src := filepath.Join(parent, "TK_creator_x_flv.mp4")
	phase5GenFLV(t, ffmpeg, src)

	final, ok := Convert(ConvertOptions{Output: src, FFmpegPath: ffmpeg})
	if !ok {
		t.Fatalf("Convert failed, final=%q", final)
	}
	want := filepath.Join(parent, "TK_creator_x.mp4")
	if final != want {
		t.Errorf("final = %q, want %q (only the filename's _flv suffix is stripped)", final, want)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("source still exists after conversion")
	}
}

// test_new_features NVENC/bitrate + test_fix_batch_r1 amf per-frame QP.
func TestPhase5EncoderArgsTable(t *testing.T) {
	cases := []struct {
		name     string
		encoder  string
		bitrate  string
		contains []string
	}{
		{"nvenc quality mode", "h264_nvenc", "", []string{"-c:v", "h264_nvenc", "-preset", "p4", "-cq", "23"}},
		{"nvenc bitrate overrides quality", "h264_nvenc", "8M", []string{"-b:v", "8M"}},
		{"qsv quality mode", "h264_qsv", "", []string{"-global_quality", "23"}},
		{"qsv bitrate", "h264_qsv", "4M", []string{"-b:v", "4M"}},
		{"amf cqp per-frame qp", "h264_amf", "", []string{"-rc", "cqp", "-qp_i", "23", "-qp_p", "23", "-qp_b", "23"}},
		{"amf bitrate", "h264_amf", "6M", []string{"-quality", "balanced", "-b:v", "6M"}},
		{"mf default bitrate", "h264_mf", "", []string{"-b:v", "4M"}},
		{"mf explicit bitrate", "h264_mf", "2M", []string{"-b:v", "2M"}},
		{"x264 quality mode", "libx264", "", []string{"-c:v", "libx264", "-crf", "23"}},
		{"x264 bitrate", "libx264", "5M", []string{"-b:v", "5M"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := EncoderArgs(tc.encoder, tc.bitrate)
			joined := strings.Join(args, " ")
			for _, want := range tc.contains {
				if !strings.Contains(joined, want) {
					t.Errorf("EncoderArgs(%q,%q) = %v, want substring %q", tc.encoder, tc.bitrate, args, want)
				}
			}
			if tc.bitrate != "" && strings.Contains(joined, "-cq") {
				t.Errorf("bitrate mode must not also carry -cq: %v", args)
			}
		})
	}
	// NVENC quality mode has no bitrate knob at all.
	for _, a := range EncoderArgs("h264_nvenc", "") {
		if a == "-b:v" {
			t.Error("nvenc quality mode unexpectedly carries -b:v")
		}
	}
}

// test_ffmpeg_resolver resolution rules (Go single-string configured path).
func TestPhase5ResolveFFmpegRules(t *testing.T) {
	// Explicit absolute path preserved verbatim.
	if got := ResolveFFmpeg(`C:\custom\ffmpeg.exe`); got != `C:\custom\ffmpeg.exe` {
		t.Errorf("explicit abs = %q", got)
	}
	// Explicit relative path preserved verbatim.
	if got := ResolveFFmpeg(`bin/ffmpeg.exe`); got != `bin/ffmpeg.exe` {
		t.Errorf("explicit relative = %q", got)
	}
	// A custom bare name not on PATH is returned unchanged (no discovery).
	const custom = "my-custom-ffmpeg-xyz123"
	if _, err := osexec.LookPath(custom); err != nil {
		if got := ResolveFFmpeg(custom); got != custom {
			t.Errorf("custom bare = %q, want unchanged %q", got, custom)
		}
	}
	// Empty config is the same as the ffmpeg default.
	if ResolveFFmpeg("") != ResolveFFmpeg("ffmpeg") {
		t.Errorf("empty config = %q, ffmpeg default = %q", ResolveFFmpeg(""), ResolveFFmpeg("ffmpeg"))
	}
	// Bare ffmpeg resolves from PATH when present.
	if found, err := osexec.LookPath("ffmpeg"); err == nil {
		if got := ResolveFFmpeg("ffmpeg"); got != found {
			t.Errorf("bare ffmpeg = %q, want PATH hit %q", got, found)
		}
	}
	if ResolveFFmpeg("ffmpeg") == "" {
		t.Error("default ffmpeg resolution returned empty")
	}
}

func TestPhase5ResolveFFprobeSibling(t *testing.T) {
	// test_ffmpeg_resolver sibling-probe cases.
	explicit := filepath.Join("customdir", "ffmpeg.exe")
	want := filepath.Join("customdir", "ffprobe.exe")
	if got := ResolveFFprobe(explicit); got != want {
		t.Errorf("ResolveFFprobe(%q) = %q, want sibling %q", explicit, got, want)
	}
	// An explicit ffprobe path is returned as-is.
	probePath := filepath.Join("customdir", "ffprobe.exe")
	if got := ResolveFFprobe(probePath); got != probePath {
		t.Errorf("ResolveFFprobe(%q) = %q, want unchanged", probePath, got)
	}
	// Default resolution yields a ffprobe-named binary.
	if got := ResolveFFprobe("ffmpeg"); !strings.Contains(strings.ToLower(filepath.Base(got)), "ffprobe") {
		t.Errorf("ResolveFFprobe(ffmpeg) = %q, want a ffprobe binary", got)
	}
}

func TestPhase5FFmpegAvailableExplicit(t *testing.T) {
	// test_ffmpeg_resolver availability cases.
	if !FFmpegAvailable(os.Args[0]) && func() bool { _, err := os.Stat(os.Args[0]); return err == nil }() {
		t.Error("existing explicit file reported unavailable")
	}
	if exe, err := os.Executable(); err == nil && !FFmpegAvailable(exe) {
		t.Error("existing explicit executable reported unavailable")
	}
	if FFmpegAvailable(phase5MissingExe(t)) {
		t.Error("missing explicit file reported available")
	}
	if !strings.Contains(MissingFFmpegMessage, "ffmpeg_path") || !strings.Contains(MissingFFmpegMessage, "PATH") {
		t.Errorf("missing-ffmpeg message not actionable: %q", MissingFFmpegMessage)
	}
}

func TestPhase5DetectEncoderMissingBinaryFails(t *testing.T) {
	// fix_batch_r3 encoder-probe failure handling: no working encoder, and
	// the failure is memoised (second call fails the same way, fast).
	bogus := phase5MissingExe(t)
	if _, err := DetectEncoder(bogus); err == nil {
		t.Fatal("DetectEncoder with a missing binary succeeded, want error")
	} else if !strings.Contains(err.Error(), "no working H.264 encoder") {
		t.Errorf("err = %v, want 'no working H.264 encoder'", err)
	}
	if _, err := DetectEncoder(bogus); err == nil {
		t.Error("second DetectEncoder (cached failure) succeeded, want error")
	}
}
