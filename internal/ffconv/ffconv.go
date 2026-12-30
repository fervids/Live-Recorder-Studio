// Package ffconv ports src/utils/ffmpeg.py + encoder.py and the recorder's
// FLV→MP4 conversion (recorder_service._convert/_decode_ok) to Go.
package ffconv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/flvstitch"
)

const MissingFFmpegMessage = "ffmpeg was not found on PATH or in a bundled/standard install location. Install FFmpeg (https://ffmpeg.org/download.html) and add its bin folder to PATH, or set ffmpeg_path in Settings to a name on PATH (ffmpeg / ffmpeg.exe) or a binary inside the app folder. The raw .flv capture is kept until ffmpeg is available."

func isWindows() bool { return runtime.GOOS == "windows" }

func exeNames() []string {
	if isWindows() {
		return []string{"ffmpeg.exe", "ffmpeg"}
	}
	return []string{"ffmpeg"}
}

// IsExplicitPath mirrors _is_explicit_path.
func IsExplicitPath(raw string) bool {
	if filepath.IsAbs(raw) {
		return true
	}
	if strings.Contains(raw, "/") || strings.Contains(raw, "\\") {
		return true
	}
	return len(raw) >= 2 && raw[1] == ':'
}

func isDefaultName(raw string) bool {
	name := raw
	if isWindows() {
		name = strings.ToLower(raw)
	}
	return name == "ffmpeg" || name == "ffmpeg.exe"
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func envPath(name string, parts ...string) string {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return ""
	}
	all := append([]string{v}, parts...)
	return filepath.Join(all...)
}

func candidateRoots() []string {
	roots := []string{}
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
		roots = append(roots, exeDir, filepath.Join(exeDir, "_internal"))
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	if v := strings.TrimSpace(os.Getenv("TIKTOK_RECORDER_DATA_DIR")); v != "" {
		roots = append(roots, v)
	}
	if appdata := envPath("LOCALAPPDATA"); appdata != "" {
		roots = append(roots,
			filepath.Join(appdata, "TikTokLiveRecorder"),
			filepath.Join(appdata, "Microsoft", "WinGet", "Packages"),
		)
	}
	if v := envPath("USERPROFILE", "scoop", "current", "bin"); v != "" {
		roots = append(roots, v)
	}
	if pf := envPath("ProgramFiles"); pf != "" {
		roots = append(roots, filepath.Join(pf, "ffmpeg", "bin"))
	}
	if pf := envPath("ProgramFiles(x86)"); pf != "" {
		roots = append(roots, filepath.Join(pf, "ffmpeg", "bin"))
	}
	if pd := envPath("ProgramData"); pd != "" {
		roots = append(roots, filepath.Join(pd, "chocolatey", "bin"))
	}
	return roots
}

func candidates() []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		if !fileExists(p) {
			return
		}
		if !isWindows() {
			if st, err := os.Stat(p); err == nil && st.Mode()&0o111 == 0 {
				return
			}
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, variable := range []string{"IMAGEIO_FFMPEG_EXE", "FFMPEG_BINARY"} {
		if v := strings.TrimSpace(os.Getenv(variable)); v != "" {
			add(v)
		}
	}
	for _, root := range candidateRoots() {
		for _, base := range []string{root, filepath.Join(root, "bin"), filepath.Join(root, "Scripts"), filepath.Join(root, ".venv", "Scripts"), filepath.Join(root, ".venv", "bin")} {
			for _, name := range exeNames() {
				add(filepath.Join(base, name))
			}
		}
	}
	// WinGet package layout globs (best-effort).
	if appdata := envPath("LOCALAPPDATA"); appdata != "" {
		packages := filepath.Join(appdata, "Microsoft", "WinGet", "Packages")
		for _, pattern := range []string{
			filepath.Join(packages, "*", "*", "bin", "ffmpeg.exe"),
			filepath.Join(packages, "ffmpeg*", "**", "ffmpeg.exe"),
		} {
			if matches, err := filepath.Glob(pattern); err == nil {
				for _, m := range matches {
					add(m)
				}
			}
		}
	}
	return out
}

// ResolveFFmpeg mirrors resolve_ffmpeg.
func ResolveFFmpeg(configured string) string {
	raw := strings.TrimSpace(configured)
	if raw == "" {
		raw = "ffmpeg"
	}
	if IsExplicitPath(raw) {
		return raw
	}
	if found, err := osexec.LookPath(raw); err == nil {
		return found
	}
	if !isDefaultName(raw) {
		return raw
	}
	for _, candidate := range candidates() {
		return candidate
	}
	return raw
}

func siblingProbe(ffmpegPath string) string {
	name := filepath.Base(ffmpegPath)
	lower := strings.ToLower(name)
	prefix := ffmpegPath[:len(ffmpegPath)-len(name)]
	suffix := filepath.Ext(name)
	if strings.Contains(lower, "ffprobe") {
		return ffmpegPath
	}
	return prefix + "ffprobe" + suffix
}

// ResolveFFprobe mirrors resolve_ffprobe.
func ResolveFFprobe(ffmpegPath string) string {
	raw := strings.TrimSpace(ffmpegPath)
	if raw == "" {
		raw = "ffmpeg"
	}
	if IsExplicitPath(raw) {
		return siblingProbe(raw)
	}
	resolved := ResolveFFmpeg(raw)
	if resolved != "ffmpeg" {
		probe := siblingProbe(resolved)
		if fileExists(probe) {
			return probe
		}
	}
	if found, err := osexec.LookPath("ffprobe"); err == nil {
		return found
	}
	return "ffprobe"
}

// FFmpegAvailable mirrors is_ffmpeg_available.
func FFmpegAvailable(configured string) bool {
	raw := strings.TrimSpace(configured)
	if raw == "" {
		raw = "ffmpeg"
	}
	if IsExplicitPath(raw) {
		st, err := os.Stat(raw)
		if err != nil || st.IsDir() {
			return false
		}
		if !isWindows() && st.Mode()&0o111 == 0 {
			return false
		}
		return true
	}
	if _, err := osexec.LookPath(raw); err == nil {
		return true
	}
	if isDefaultName(raw) {
		return len(candidates()) > 0
	}
	return false
}

// --- encoder detection (mirror utils/encoder.py) ------------------------------

var encoderCandidates = []string{"h264_nvenc", "h264_qsv", "h264_amf", "h264_mf", "libx264"}

type encoderCache struct {
	ok       map[string]string
	failTill map[string]time.Time
}

var encCache = &encoderCache{ok: map[string]string{}, failTill: map[string]time.Time{}}

var encMu = &struct{ ch chan struct{} }{ch: make(chan struct{}, 1)}

// DetectEncoder mirrors detect_encoder (probe-once with failure TTL).
func DetectEncoder(ffmpegPath string) (string, error) {
	key := ffmpegPath
	if key == "" {
		key = "ffmpeg"
	}
	encMu.ch <- struct{}{}
	if v, ok := encCache.ok[key]; ok {
		<-encMu.ch
		return v, nil
	}
	if until, ok := encCache.failTill[key]; ok && time.Now().Before(until) {
		<-encMu.ch
		return "", fmt.Errorf("no working H.264 encoder")
	}
	delete(encCache.failTill, key)
	<-encMu.ch

	binary := ResolveFFmpeg(ffmpegPath)
	if binary == "" {
		binary = "ffmpeg"
	}
	for _, encoder := range encoderCandidates {
		if probeEncoder(binary, encoder) {
			encMu.ch <- struct{}{}
			encCache.ok[key] = encoder
			<-encMu.ch
			return encoder, nil
		}
	}
	encMu.ch <- struct{}{}
	encCache.failTill[key] = time.Now().Add(120 * time.Second)
	<-encMu.ch
	return "", fmt.Errorf("no working H.264 encoder")
}

func probeEncoder(binary, encoder string) (ok bool) {
	defer func() { _ = recover() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, binary, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=30", "-t", "1",
		"-c:v", encoder, "-f", "null", "-")
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = noWindowAttrs()
	return cmd.Run() == nil
}

// ResolveEncoder mirrors resolve_encoder.
func ResolveEncoder(choice, ffmpegPath string) (string, error) {
	if choice != "" && choice != "auto" {
		return choice, nil
	}
	if ffmpegPath == "" {
		ffmpegPath = "ffmpeg"
	}
	return DetectEncoder(ffmpegPath)
}

// EncoderArgs mirrors encoder_args (crf 23).
func EncoderArgs(encoder, bitrate string) []string {
	crf := "23"
	switch encoder {
	case "h264_nvenc":
		if bitrate != "" {
			return []string{"-c:v", "h264_nvenc", "-preset", "p4", "-b:v", bitrate}
		}
		return []string{"-c:v", "h264_nvenc", "-preset", "p4", "-cq", crf}
	case "h264_qsv":
		if bitrate != "" {
			return []string{"-c:v", "h264_qsv", "-preset", "medium", "-b:v", bitrate}
		}
		return []string{"-c:v", "h264_qsv", "-preset", "medium", "-global_quality", crf}
	case "h264_amf":
		if bitrate != "" {
			return []string{"-c:v", "h264_amf", "-quality", "balanced", "-b:v", bitrate}
		}
		return []string{"-c:v", "h264_amf", "-quality", "balanced", "-rc", "cqp", "-qp_i", crf, "-qp_p", crf, "-qp_b", crf}
	case "h264_mf":
		b := bitrate
		if b == "" {
			b = "4M"
		}
		return []string{"-c:v", "h264_mf", "-b:v", b}
	default:
		if bitrate != "" {
			return []string{"-c:v", "libx264", "-preset", "veryfast", "-b:v", bitrate}
		}
		return []string{"-c:v", "libx264", "-preset", "veryfast", "-crf", crf}
	}
}

// --- conversion (mirror recorder_service._convert/_decode_ok) -----------------

var decodeMarkers = []string{
	"error while decoding", "first_mb_in_slice", "decode_slice_header",
	"cabac decode", "concealing", "corrupted", "invalid nal",
	"non-existing pps", "out of range",
}

// DecodeOK mirrors _decode_ok.
func DecodeOK(path, ffmpegPath string) bool {
	binary := ResolveFFmpeg(ffmpegPath)
	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, binary, "-v", "error", "-i", path, "-f", "null", "-")
	cmd.SysProcAttr = noWindowAttrs()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exitErr *osexec.ExitError
		if errors.As(err, &exitErr) {
			return false
		}
		// Launch failure: validation is a safety net, never a failure here.
		return true
	}
	text := strings.ToLower(stderr.String())
	for _, marker := range decodeMarkers {
		if strings.Contains(text, marker) {
			return false
		}
	}
	return true
}

// Renamed mirrors _renamed.
func Renamed(p, ext string) string {
	dir := filepath.Dir(p)
	name := filepath.Base(p)
	var base string
	if strings.HasSuffix(name, "_flv.mp4") {
		base = strings.TrimSuffix(name, "_flv.mp4")
	} else {
		base = strings.TrimSuffix(name, filepath.Ext(name))
	}
	return filepath.Join(dir, base+ext)
}

// UniqueHonestFLVPath mirrors _unique_honest_flv_path.
func UniqueHonestFLVPath(output string) string {
	honest := Renamed(output, ".flv")
	if _, err := os.Lstat(honest); err != nil {
		return honest
	}
	stem := strings.TrimSuffix(honest, filepath.Ext(honest))
	suffix := filepath.Ext(honest)
	for counter := 1; ; counter++ {
		candidate := fmt.Sprintf("%s_%d%s", stem, counter, suffix)
		if _, err := os.Lstat(candidate); err != nil {
			return candidate
		}
	}
}

// DiscardPartialOutputs mirrors _discard_partial_outputs.
func DiscardPartialOutputs(p string) {
	candidates := []string{p}
	if matches, err := filepath.Glob(filepath.Join(filepath.Dir(p), strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))+".tmp*.mp4")); err == nil {
		candidates = append(candidates, matches...)
	}
	for _, c := range candidates {
		_ = os.Remove(c)
	}
}

// ConvertOptions mirrors _convert inputs.
type ConvertOptions struct {
	Output        string
	Bitrate       string
	Encoder       string
	FFmpegPath    string
	ForceReencode bool
	Validate      bool
	EmitLog       func(string) // "log" event messages
	EmitError     func(string) // "error" event messages
}

// Convert mirrors _convert (upstream recorder_service._convert and
// video_management.convert_to_mp4): returns (finalPath, convertedOK).
// FLV recordings are stitched and checked; on a stitch or conversion problem
// both the converted MP4 and the raw FLV are kept for repair, and convertedOK is
// false so callers point at the raw capture.
func Convert(opts ConvertOptions) (string, bool) {
	outMP4 := Renamed(opts.Output, ".mp4")
	ffmpeg := ResolveFFmpeg(opts.FFmpegPath)
	copyVideo := opts.Bitrate == "" && !opts.ForceReencode
	videoArgs := []string{"-c", "copy"}
	if !copyVideo {
		enc, err := ResolveEncoder(opts.Encoder, ffmpeg)
		if err != nil {
			return convertFail(opts, outMP4, err)
		}
		videoArgs = append(EncoderArgs(enc, opts.Bitrate), "-c:a", "copy")
		if opts.ForceReencode && opts.EmitLog != nil {
			opts.EmitLog("Re-encoding video after a stream change SPS/PPS update.")
		}
	}
	stitch, stitchErr := flvstitch.PlanFLVStitch(opts.Output)
	problem := ""
	if stitchErr != nil {
		problem = fmt.Sprintf("its stream connections could not be read (%s)", stitchErr.Error())
	} else if stitch != nil {
		problem = strings.Join(stitch.Report.Problems, "; ")
		if stitch.Report.Connections > 1 && opts.EmitLog != nil {
			details := []string{}
			if stitch.Report.ResentMS > 0 {
				details = append(details, fmt.Sprintf("%.1fs sent twice removed", float64(stitch.Report.ResentMS)/1000))
			}
			if stitch.Report.MissingMS > 0 {
				details = append(details, fmt.Sprintf("%.1fs not recorded between connections", float64(stitch.Report.MissingMS)/1000))
			}
			if stitch.Report.Restarts > 0 {
				details = append(details, fmt.Sprintf("%d timestamp restart(s) joined", stitch.Report.Restarts))
			}
			summary := ""
			if len(details) > 0 {
				summary = " (" + strings.Join(details, ", ") + ")"
			}
			opts.EmitLog(fmt.Sprintf("Joining %d stream connections%s.", stitch.Report.Connections, summary))
		}
	}
	configs := &flvstitch.FlvVideoConfigs{}
	inBand := copyVideo && stitch != nil && stitch.VideoSetups > 1
	hasHEVC := stitch != nil && stitch.VideoCodecs[flvstitch.FLVHEVC]
	if copyVideo && hasHEVC && len(stitch.VideoCodecs) == 1 {
		// Apple players open H.265 only under this tag.
		videoArgs = append(videoArgs, "-tag:v", "hvc1")
	}
	// A single clean connection converts directly as before. Pipe through the
	// stitcher when joining connections, adding configurations/HEVC, or
	// dropping a partial trailing tag left when capture stopped mid-write
	// (raw FLV files fed directly to FFmpeg would corrupt the final frame).
	usePipe := stitch != nil && (stitch.Parts > 1 || inBand || hasHEVC || stitch.TrailingBytes > 0)
	args := []string{"-hide_banner", "-y"}
	if stitch != nil {
		// Info level keeps FFmpeg's damage warnings and final time= progress line.
		args = append(args, "-loglevel", "info", "-nostats")
	} else {
		args = append(args, "-loglevel", "error")
	}
	if usePipe {
		args = append(args, "-f", "flv", "-i", "pipe:0")
	} else {
		args = append(args, "-fflags", "+genpts", "-i", opts.Output, "-avoid_negative_ts", "make_zero")
	}
	args = append(args, videoArgs...)
	args = append(args, "-movflags", "+faststart", outMP4)

	var notes string
	var runErr error
	if usePipe {
		notes, runErr = convertStitched(ffmpeg, args, opts.Output, stitch, configs, inBand)
	} else {
		notes, runErr = runDirect(ffmpeg, args)
	}
	if runErr != nil {
		return convertFail(opts, outMP4, runErr)
	}
	if st, err := os.Stat(outMP4); err != nil || st.Size() == 0 {
		return convertFail(opts, outMP4, fmt.Errorf("ffmpeg produced no usable MP4"))
	}
	if trimmed := strings.TrimSpace(notes); trimmed != "" && stitch == nil && opts.EmitLog != nil {
		opts.EmitLog("ffmpeg conversion notes: " + truncateRunes(trimmed, 400))
	}
	if opts.Validate && !DecodeOK(outMP4, ffmpeg) {
		return convertFail(opts, outMP4, fmt.Errorf("converted MP4 failed decode validation"))
	}
	// FFmpeg before 8.0 keeps only the first video configuration; add the entries
	// from the FLV and make every sample entry's size agree with its SPS.
	hasAllEntries := true
	if copyVideo {
		var err error
		hasAllEntries, err = flvstitch.AddSampleEntries(outMP4, configs)
		if err != nil {
			hasAllEntries = false
			if opts.EmitLog != nil {
				opts.EmitLog(fmt.Sprintf("Cannot add sample entries to %s: %s", outMP4, err.Error()))
			}
		}
	}
	if _, err := flvstitch.FixMP4Dimensions(outMP4); err != nil && opts.EmitLog != nil {
		opts.EmitLog(fmt.Sprintf("Cannot correct the picture sizes in %s: %s. Apple players may stop where the resolution changes.", outMP4, err.Error()))
	}
	if !hasAllEntries && problem == "" {
		problem = "its video changes format mid-stream and the MP4 holds only the first format (FFmpeg 8.0 or newer keeps them all)"
	}
	if stitch != nil && problem == "" {
		problem = findConversionProblem(notes, stitch.Report.Duration)
	}
	if problem != "" {
		return preserveRawForRepair(opts, outMP4, problem)
	}
	// Success: remove (or honestly rename) the raw capture.
	if err := os.Remove(opts.Output); err != nil {
		renamed := false
		rawFLV := UniqueHonestFLVPath(opts.Output)
		if fileExists(opts.Output) {
			if rerr := os.Rename(opts.Output, rawFLV); rerr == nil {
				renamed = true
			} else if rerr2 := os.Rename(opts.Output, opts.Output+".partial"); rerr2 == nil {
				renamed = true
			}
		}
		if fileExists(opts.Output) && !renamed && opts.EmitError != nil {
			opts.EmitError(fmt.Sprintf("Raw capture could not be renamed or removed: %s", opts.Output))
		}
		if opts.EmitLog != nil {
			opts.EmitLog(fmt.Sprintf("Raw capture removal failed; converted MP4 exists: %s", err.Error()))
		}
	}
	return outMP4, true
}

func convertFail(opts ConvertOptions, outMP4 string, cause error) (string, bool) {
	rawPath := opts.Output
	source := opts.Output
	rawFLV := UniqueHonestFLVPath(opts.Output)
	if rawFLV != source {
		if _, err := os.Lstat(source); err == nil {
			if rerr := os.Rename(source, rawFLV); rerr == nil {
				rawPath = rawFLV
			} else if rerr2 := os.Rename(source, source+".partial"); rerr2 == nil {
				rawPath = source + ".partial"
			} else {
				if opts.EmitError != nil {
					opts.EmitError(fmt.Sprintf("Could not preserve misnamed raw capture %s: %s", source, rerr2.Error()))
				}
				if opts.EmitLog != nil {
					opts.EmitLog(fmt.Sprintf("Could not preserve raw FLV rename; quarantine attempted: %s", rerr.Error()))
				}
			}
		}
	}
	DiscardPartialOutputs(outMP4)
	if opts.EmitError != nil {
		opts.EmitError(fmt.Sprintf("ffmpeg conversion failed — kept raw capture: %s", cause.Error()))
	}
	return rawPath, false
}

func isLaunchError(err error) bool {
	var execErr *osexec.Error
	if errors.As(err, &execErr) {
		return true
	}
	return errors.Is(err, os.ErrNotExist)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
