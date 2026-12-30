package videoedit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/recordings"
)

// claimTrimOutput picks <stem>_trim.mp4 beside src, then <stem>_trim-2.mp4,
// -3, ... (server.py _video_output_path, _VIDEO_MAX_COLLISIONS=99). A
// candidate is taken when the mp4 lexists; leftover companions are replaced.
func claimTrimOutput(src string) (string, error) {
	dir := filepath.Dir(src)
	base := filepath.Base(src)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	for i := 1; i <= 99; i++ {
		name := stem + "_trim.mp4"
		if i > 1 {
			name = fmt.Sprintf("%s_trim-%d.mp4", stem, i)
		}
		candidate := filepath.Join(dir, name)
		if !lexists(candidate) {
			return candidate, nil
		}
	}
	return "", trimErr("Could not find a free output name")
}

// Trim cuts [startSec, endSec) from src into a new MP4 beside it
// (<stem>_trim.mp4, collision-suffixed), mirroring trim_clip
// (video_editor.py:502) plus the server's output-name claiming. It writes
// the .json sidecar and .jpg thumbnail like recordings (via finalizeTrim),
// removes partials on failure, calls progress with clamped monotonic
// percentages ending at 100, and returns the final path. The source is
// never modified.
func Trim(ctx context.Context, ffmpegPath, src string, startSec, endSec float64, mode string, progress func(pct float64)) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := validateTrimArgsCmd(src, startSec, endSec, mode)
	if err != nil {
		return "", err
	}
	out, err := claimTrimOutput(src)
	if err != nil {
		return "", err
	}
	if _, err := trimToPath(ctx, ffmpegPath, src, out, startSec, endSec, normalized, progress); err != nil {
		return "", err
	}
	return out, nil
}

// validateTrimArgsCmd is ValidateTrimArgs plus the normalized mode.
func validateTrimArgsCmd(src string, startSec, endSec float64, mode string) (string, error) {
	if err := ValidateTrimArgs(src, startSec, endSec, mode); err != nil {
		return "", err
	}
	return normalizeMode(mode)
}

type trimOutcome struct {
	duration float64
	size     int64
}

// trimToPath is trim_clip (video_editor.py:520-585) with an explicit output
// path: resolve ffmpeg once, build argv (precise resolves an encoder like
// Python, falling back to libx264), mkdir, run with progress, verify,
// probe, finalize. Any failure before a verified output removes the
// partial output plus .json/.jpg companions (_cleanup).
func trimToPath(ctx context.Context, ffmpegPath, src, dst string, startSec, endSec float64, mode string, progress func(pct float64)) (trimOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ffmpeg := ffconv.ResolveFFmpeg(ffmpegPath)
	duration := endSec - startSec

	encoder := "libx264"
	if mode != "fast" {
		// Python raises TrimError("No working H.264 encoder") here; the
		// Go port falls back to libx264 (see package doc).
		if detected, err := ffconv.ResolveEncoder("auto", ffmpeg); err == nil && detected != "" {
			encoder = detected
		}
	}
	args := buildTrimArgs(ffmpeg, src, dst, startSec, endSec, mode, encoder)

	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return trimOutcome{}, trimErr("Could not create the output directory")
	}

	tracker := &progressTracker{cb: progress}
	if err := runTrimFFmpeg(ctx, args, duration, tracker); err != nil {
		cleanupTrimOutput(dst)
		return trimOutcome{}, err
	}
	st, err := os.Stat(dst)
	if err != nil {
		cleanupTrimOutput(dst)
		if os.IsNotExist(err) {
			return trimOutcome{}, trimErr("ffmpeg produced an empty output file")
		}
		return trimOutcome{}, trimErr("Could not inspect ffmpeg output")
	}
	if st.IsDir() || st.Size() == 0 {
		cleanupTrimOutput(dst)
		return trimOutcome{}, trimErr("ffmpeg produced an empty output file")
	}

	// Probe for the real duration; fall back to the requested span
	// (video_editor.py:570-573). Like Python (which sees only the defaults
	// dict), use whatever duration was parsed, error or not.
	actual := duration
	if probed, _ := Probe(dst, ffmpeg); isFinite(probed.Duration) && probed.Duration > 0 {
		actual = probed.Duration
	}

	// Metadata is nice to have; the trimmed video itself succeeded.
	finalizeTrim(ctx, ffmpeg, src, dst, actual, startSec, endSec, mode)

	tracker.update(100.0)
	st, err = os.Stat(dst)
	if err != nil {
		return trimOutcome{}, trimErr("Could not inspect output size")
	}
	return trimOutcome{duration: actual, size: st.Size()}, nil
}

// cleanupTrimOutput mirrors _cleanup (video_editor.py:149).
func cleanupTrimOutput(out string) {
	for _, f := range []string{out, recordings.CompanionPath(out, ".json"), recordings.CompanionPath(out, ".jpg")} {
		_ = os.Remove(f)
	}
}

// runTrimFFmpeg mirrors _run_ffmpeg (video_editor.py:393): stdout progress
// is streamed line by line while stderr is drained concurrently (discarded
// here — Python only keeps a bounded tail for its debug log, never for
// errors). The process is bounded by TrimTimeout and killed on any
// failure; a parent-context cancellation is returned as ctx.Err().
func runTrimFFmpeg(ctx context.Context, args []string, duration float64, tracker *progressTracker) error {
	runCtx, cancel := context.WithTimeout(ctx, TrimTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, args[0], args[1:]...)
	cmd.SysProcAttr = noWindowAttrs()
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return trimErr("Could not launch ffmpeg")
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return trimErr("Could not launch ffmpeg")
	}
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return trimErr("Could not launch ffmpeg")
	}
	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, stderrPipe)
		close(stderrDone)
	}()

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		if pct, ok := parseProgress(scanner.Text(), duration); ok {
			tracker.update(pct)
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	select {
	case <-stderrDone:
	case <-time.After(time.Second):
		_ = stderrPipe.Close()
		_ = stdoutPipe.Close()
		select {
		case <-stderrDone:
		case <-time.After(time.Second):
			// Python gives up joining its daemon reader likewise; the
			// dead process's pipe EOF ends the goroutine right after.
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return trimErr("Timed out while trimming the clip")
	}
	if scanErr != nil {
		return trimErr("Lost contact with the ffmpeg encoder")
	}
	if waitErr != nil {
		code := -1
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		}
		return trimErr("ffmpeg failed while trimming (exit code %d)", code)
	}
	return nil
}

// exitCodeOf extracts a process exit code, or -1 (Python's signal death).
func exitCodeOf(err error) int {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// runFFmpegSimple runs ffmpeg to completion discarding stdout/stderr (like
// the DEVNULL/PIPE captures in optimize/repair; stderr detail is never
// returned). label phrases the generic messages ("optimizing", ...).
func runFFmpegSimple(ctx context.Context, args []string, timeout time.Duration, label string) error {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, args[0], args[1:]...)
	cmd.SysProcAttr = noWindowAttrs()
	cmd.Stdout = nil
	cmd.Stderr = io.Discard
	err := cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return trimErr("Timed out while %s", label)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return trimErr("ffmpeg failed while %s (exit code %d)", label, exitErr.ExitCode())
	}
	return trimErr("Could not launch ffmpeg")
}

// finalizeTrim mirrors _finalize (video_editor.py:333): merge the source
// sidecar with trim fields, write <clip>.json, and extract a thumbnail at
// min(1, duration/2) — thumbnail failures only remove the partial .jpg.
func finalizeTrim(ctx context.Context, ffmpeg, src, dst string, duration, start, end float64, mode string) {
	data := readSidecarMap(recordings.ExistingCompanion(src, ".json"))
	var size int64
	if st, err := os.Stat(dst); err == nil {
		size = st.Size()
	}
	data["duration"] = duration
	data["bytes"] = size
	data["file"] = filepath.Base(dst)
	data["source"] = src
	data["trim_start"] = start
	data["trim_end"] = end
	data["trim_mode"] = mode
	if recordings.EnsureCompanionDir(dst) != nil {
		return
	}
	if buf, err := marshalSidecar(data); err == nil {
		_ = os.WriteFile(recordings.CompanionPath(dst, ".json"), buf, 0o644)
	}

	thumbAt := duration / 2.0
	if thumbAt < 0 {
		thumbAt = 0
	}
	if thumbAt > 1 {
		thumbAt = 1
	}
	thumb := recordings.CompanionPath(dst, ".jpg")
	args := []string{
		ffmpeg, "-y", "-loglevel", "error",
		"-ss", formatTimestamp(thumbAt), "-i", dst,
		"-frames:v", "1", "-vf", "scale=320:-2", "-q:v", "4", thumb,
	}
	if err := runFFmpegSimple(ctx, args, ThumbnailTimeout, "thumbnailing"); err != nil {
		_ = os.Remove(thumb)
	}
}

// readSidecarMap mirrors _read_sidecar (video_editor.py:324): a JSON object
// or {} when missing/corrupt.
func readSidecarMap(path string) map[string]any {
	out := map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return out
	}
	return m
}

// marshalSidecar renders the sidecar like Python's json.dumps(indent=2,
// ensure_ascii=False) without a trailing newline. Keys are sorted by Go's
// map marshaling (Python preserves insertion order — cosmetic only).
func marshalSidecar(data map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(data); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
