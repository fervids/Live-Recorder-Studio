// Package videoedit ports src/gui/webapp/video_editor.py: frame-accurate
// ("precise": input seeking + re-encode) and stream-copy ("fast": cut lands
// on the nearest keyframe) trims of already-recorded MP4s, ffprobe probing,
// ffmpeg -progress parsing, and the faststart/repair remuxes that live in
// state.py's optimize_recording/repair_timestamps.
//
// No ffmpeg stderr is ever exposed through an error: failures surface as
// short TrimError messages safe for API clients (video_editor.py:16-17).
//
// Deviations forced by the Go API contract:
//   - Trim derives the output name (<stem>_trim.mp4, then -2, -3, ... up to
//     99, mirroring server.py's _video_output_path) instead of taking an
//     explicit output path like trim_clip; the explicit-path core is
//     trimToPath, used by TrimJobManager.
//   - The exported BuildTrimArgs is a pure builder and always emits the
//     libx264/crf=20 precise form (the encoder Python's tests mock). Trim
//     itself resolves an encoder via ffconv (auto-detect, falling back to
//     libx264) exactly like trim_clip's resolve_encoder call.
//   - Optimize/Repair take no Library, so the safe-path, pending-delete and
//     active checks state.py performs around them stay with the caller.
package videoedit

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Timeouts mirroring video_editor.py:44-50 (TRIM_TIMEOUT=7200,
// PROBE_TIMEOUT=30, THUMB_TIMEOUT=120) and state.py's optimize (1800s) /
// repair (7200s) subprocess timeouts.
const (
	TrimTimeout      = 7200 * time.Second
	ProbeTimeout     = 30 * time.Second
	ThumbnailTimeout = 120 * time.Second
	OptimizeTimeout  = 1800 * time.Second
	RepairTimeout    = 7200 * time.Second
	MaxJobs          = 50 // MAX_JOBS (video_editor.py:49)
	MaxTrimWorkers   = 4  // MAX_TRIM_WORKERS (video_editor.py:51)
)

// TrimError is a validation or ffmpeg failure with a message safe for API
// clients (video_editor.py:54).
type TrimError struct{ Msg string }

func (e *TrimError) Error() string { return e.Msg }

func trimErr(format string, args ...any) error {
	return &TrimError{Msg: fmt.Sprintf(format, args...)}
}

func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// lexists mirrors os.path.lexists (video_editor.py:115): a dangling symlink
// counts as existing.
func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// withExt mirrors Path.with_suffix: replace the final suffix of path.
func withExt(path, ext string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ext
}

// ValidateTrimArgs mirrors the source/range/mode parts of _validate
// (video_editor.py:96-128) whose messages match Python exactly. The output
// path checks (_validate also requires a free .mp4 output) do not apply:
// Trim claims its own output name.
func ValidateTrimArgs(src string, startSec, endSec float64, mode string) error {
	st, err := os.Stat(src)
	if err != nil || st.IsDir() {
		return trimErr("Source file does not exist")
	}
	if !isFinite(startSec) {
		return trimErr("start must be a finite number")
	}
	if !isFinite(endSec) {
		return trimErr("end must be a finite number")
	}
	if startSec < 0 {
		return trimErr("Start time must be zero or greater")
	}
	if endSec <= startSec {
		return trimErr("End time must be greater than start time")
	}
	if _, err := normalizeMode(mode); err != nil {
		return err
	}
	return nil
}

func normalizeMode(mode string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized != "fast" && normalized != "precise" {
		return "", trimErr("Mode must be 'fast' or 'precise'")
	}
	return normalized, nil
}

// validateTrimArgsFull is _validate verbatim, including the output checks,
// returning the normalized mode. Used by TrimJobManager.start, which (like
// Python) takes an explicit output path.
func validateTrimArgsFull(src, out string, startSec, endSec float64, mode string) (string, error) {
	st, err := os.Stat(src)
	if err != nil || st.IsDir() {
		return "", trimErr("Source file does not exist")
	}
	if !strings.EqualFold(filepath.Ext(out), ".mp4") {
		return "", trimErr("Output file must be an .mp4 file")
	}
	for _, f := range []string{out, withExt(out, ".json"), withExt(out, ".jpg")} {
		if lexists(f) {
			return "", trimErr("Output file or companion already exists")
		}
	}
	if !isFinite(startSec) {
		return "", trimErr("start must be a finite number")
	}
	if !isFinite(endSec) {
		return "", trimErr("end must be a finite number")
	}
	if startSec < 0 {
		return "", trimErr("Start time must be zero or greater")
	}
	if endSec <= startSec {
		return "", trimErr("End time must be greater than start time")
	}
	return normalizeMode(mode)
}

// formatTimestamp mirrors _fmt (video_editor.py:131): plain fixed-point
// decimal with 17 fractional digits, trailing zeros/dot stripped, -0 → "0",
// integers gain a ".0". Callers guarantee finite input (validated first).
func formatTimestamp(value float64) string {
	text := fmt.Sprintf("%.17f", value)
	text = strings.TrimRight(text, "0")
	text = strings.TrimRight(text, ".")
	if text == "" || text == "-0" {
		return "0"
	}
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

// FormatTimestamp is formatTimestamp exported for argv inspection/tests.
func FormatTimestamp(value float64) string { return formatTimestamp(value) }

// h264EncoderArgs mirrors utils.encoder.encoder_args(encoder, crf=crf)
// with no bitrate (encoder.py:87), parameterized by crf because ffconv's
// EncoderArgs fixes crf=23 while trims use crf=20 (video_editor.py:541).
func h264EncoderArgs(encoder string, crf int) []string {
	c := strconv.Itoa(crf)
	switch encoder {
	case "h264_nvenc":
		return []string{"-c:v", "h264_nvenc", "-preset", "p4", "-cq", c}
	case "h264_qsv":
		return []string{"-c:v", "h264_qsv", "-preset", "medium", "-global_quality", c}
	case "h264_amf":
		return []string{"-c:v", "h264_amf", "-quality", "balanced", "-rc", "cqp",
			"-qp_i", c, "-qp_p", c, "-qp_b", c}
	case "h264_mf":
		return []string{"-c:v", "h264_mf", "-b:v", "4M"}
	default:
		return []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", c}
	}
}

// BuildTrimArgs builds the full ffmpeg argv (binary first) for a trim,
// mirroring trim_clip's command construction (video_editor.py:527-550)
// with the libx264 precise encoder. Mode is normalized like _validate
// (trim/lowercase); an unrecognized mode takes the precise branch — call
// ValidateTrimArgs first, as Trim does.
func BuildTrimArgs(ffmpeg, src, dst string, startSec, endSec float64, mode string) []string {
	return buildTrimArgs(ffmpeg, src, dst, startSec, endSec, mode, "libx264")
}

func buildTrimArgs(ffmpeg, src, dst string, startSec, endSec float64, mode, encoder string) []string {
	common := []string{
		ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-ss", formatTimestamp(startSec), "-i", src, "-t", formatTimestamp(endSec - startSec),
	}
	tail := []string{"-movflags", "+faststart", "-progress", "pipe:1", "-nostats", dst}
	var mid []string
	if strings.ToLower(strings.TrimSpace(mode)) == "fast" {
		mid = []string{"-c", "copy", "-avoid_negative_ts", "make_zero"}
	} else {
		mid = append(h264EncoderArgs(encoder, 20), "-c:a", "aac", "-b:a", "192k")
	}
	args := make([]string, 0, len(common)+len(mid)+len(tail))
	args = append(args, common...)
	args = append(args, mid...)
	args = append(args, tail...)
	return args
}

// ParseClock parses HH:MM:SS.ss (or MM:SS / SS) into seconds, mirroring
// _parse_clock (video_editor.py:186). ok=false for other shapes/values.
func ParseClock(raw string) (float64, bool) {
	parts := strings.Split(raw, ":")
	if len(parts) < 1 || len(parts) > 3 {
		return 0, false
	}
	nums := make([]float64, len(parts))
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return 0, false
		}
		nums[i] = v
	}
	switch len(nums) {
	case 3:
		return nums[0]*3600 + nums[1]*60 + nums[2], true
	case 2:
		return nums[0]*60 + nums[1], true
	default:
		return nums[0], true
	}
}

// ParseProgress extracts a percentage from one ffmpeg -progress line,
// mirroring _parse_progress (video_editor.py:202). out_time_ms is in
// microseconds despite the name. The result may exceed 100 (clamping is
// the progress tracker's job, as in _Progress.update).
func ParseProgress(line string, duration float64) (float64, bool) {
	if line == "" || !strings.Contains(line, "=") || !(duration > 0) {
		return 0, false
	}
	key, raw, _ := strings.Cut(line, "=")
	key = strings.ToLower(strings.TrimSpace(key))
	raw = strings.TrimSpace(raw)
	var seconds float64
	switch key {
	case "out_time_ms":
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return 0, false
		}
		seconds = v / 1_000_000.0
	case "out_time":
		v, ok := ParseClock(raw)
		if !ok {
			return 0, false
		}
		seconds = v
	default:
		return 0, false
	}
	if !isFinite(seconds) || seconds < 0 {
		return 0, false
	}
	return seconds / duration * 100.0, true
}

// parseProgress is the internal spelling used by the trim runner.
func parseProgress(line string, duration float64) (float64, bool) {
	return ParseProgress(line, duration)
}

// progressTracker mirrors _Progress (video_editor.py:158): clamp to
// 0..100, never emit a lower (or duplicate) value, and never let a
// panicking UI callback interrupt the ffmpeg read loop.
type progressTracker struct {
	cb   func(pct float64)
	last float64
}

func (p *progressTracker) update(percent float64) {
	if !isFinite(percent) {
		return
	}
	v := math.Min(100, math.Max(0, percent))
	if v <= p.last {
		return
	}
	p.last = v
	if p.cb == nil {
		return
	}
	defer func() { _ = recover() }()
	p.cb(v)
}
