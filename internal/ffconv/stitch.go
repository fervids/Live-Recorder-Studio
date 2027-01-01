package ffconv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/flvstitch"
)

// FFmpeg messages printed when an FLV recording has broken timestamps or tags.
// The MP4 then stutters or jumps. A conversion that silently loses content is
// caught by the duration check.
var damageWarnings = regexp.MustCompile(`Non-monoton(?:ic|ous) DTS|Packet mismatch|Concatenated FLV`)
var outputTime = regexp.MustCompile(`time=(\d+):(\d+):(\d+(?:\.\d+)?)`)

const maxMissingSeconds = 5

// pipeWriter feeds one whole stitched FLV tag at a time into FFmpeg's stdin,
// collecting the video configurations and rewriting codec-id-12 HEVC tags.
type pipeWriter struct {
	pipe    io.Writer
	configs *flvstitch.FlvVideoConfigs
	inBand  bool
}

func (w *pipeWriter) Write(data []byte) (int, error) {
	tag := data
	if w.inBand {
		tag = w.configs.WithParameterSets(tag)
	}
	if len(tag) >= 11+4 {
		w.configs.Add(tag[:11], tag[11:len(tag)-4])
	}
	tag = flvstitch.EnhancedHEVCTag(tag)
	total := len(data)
	for len(tag) > 0 {
		n, err := w.pipe.Write(tag)
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.ErrShortWrite
		}
		tag = tag[n:]
	}
	return total, nil
}

// runDirect converts a file without stitching and returns FFmpeg's stderr.
func runDirect(ffmpeg string, args []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, ffmpeg, args...)
	cmd.SysProcAttr = noWindowAttrs()
	cmd.Stdout = nil
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if isLaunchError(err) {
		return stderr.String(), fmt.Errorf("ffmpeg could not be launched: %s", MissingFFmpegMessage)
	}
	return stderr.String(), err
}

// convertStitched pipes the stitched recording into FFmpeg and returns its stderr.
func convertStitched(ffmpeg string, args []string, src string, stitch *flvstitch.FlvStitch,
	configs *flvstitch.FlvVideoConfigs, inBand bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()
	cmd := osexec.CommandContext(ctx, ffmpeg, args...)
	cmd.SysProcAttr = noWindowAttrs()
	cmd.Stdout = nil
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("ffmpeg could not be launched: %s", MissingFFmpegMessage)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return "", fmt.Errorf("ffmpeg could not be launched: %s", MissingFFmpegMessage)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stderrPipe.Close()
		return "", fmt.Errorf("ffmpeg could not be launched: %s", MissingFFmpegMessage)
	}
	var stderr bytes.Buffer
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(&stderr, stderrPipe)
		close(drained)
	}()
	writer := &pipeWriter{pipe: stdin, configs: configs, inBand: inBand}
	writeErr := flvstitch.WriteFLVStitch(src, stitch, writer)
	// Once FFmpeg has exited, closing stdin fails (EPIPE on POSIX, EINVAL on Windows).
	_ = stdin.Close()
	<-drained
	waitErr := cmd.Wait()
	notes := stderr.String()
	if writeErr != nil {
		return notes, fmt.Errorf("cannot read %s: %w", src, writeErr)
	}
	if waitErr != nil {
		return notes, fmt.Errorf("ffmpeg produced no usable MP4")
	}
	return notes, nil
}

// findConversionProblem describes why a finished conversion looks damaged, or
// returns an empty string.
func findConversionProblem(stderr string, expectedDuration *float64) string {
	warnings := damageWarnings.FindAllString(stderr, -1)
	if len(warnings) > 0 {
		counts := map[string]int{}
		order := []string{}
		for _, name := range warnings {
			// FFmpeg 6.0 and older spell it "Non-monotonous".
			if name == "Non-monotonous DTS" {
				name = "Non-monotonic DTS"
			}
			if counts[name] == 0 {
				order = append(order, name)
			}
			counts[name]++
		}
		parts := []string{}
		for _, name := range order {
			parts = append(parts, fmt.Sprintf("%dx '%s'", counts[name], name))
		}
		return "FFmpeg reported a damaged stream (" + strings.Join(parts, ", ") + ")"
	}
	if expectedDuration == nil {
		return ""
	}
	times := outputTime.FindAllStringSubmatch(stderr, -1)
	if len(times) == 0 {
		return "FFmpeg did not report how long the MP4 is"
	}
	last := times[len(times)-1]
	hours, _ := strconv.Atoi(last[1])
	minutes, _ := strconv.Atoi(last[2])
	seconds, _ := strconv.ParseFloat(last[3], 64)
	duration := float64(hours)*3600 + float64(minutes)*60 + seconds
	if duration < *expectedDuration-maxMissingSeconds {
		return fmt.Sprintf("the MP4 is %.0fs long while %.0fs were recorded", duration, *expectedDuration)
	}
	return ""
}

// KeptRawMessage is the status line after Convert returned false. The MP4 is
// still there when the conversion finished but looks damaged.
func KeptRawMessage(output, raw string) string {
	if mp4 := Renamed(output, ".mp4"); mp4 != raw && fileExists(mp4) {
		return fmt.Sprintf("Saved %s, but the conversion found problems. Raw capture kept: %s", filepath.Base(mp4), filepath.Base(raw))
	}
	return "Conversion failed; raw capture kept: " + filepath.Base(raw)
}

// preserveRawForRepair keeps both the converted MP4 and the raw FLV capture so
// the recording can be repaired. The caller reports converted=false.
func preserveRawForRepair(opts ConvertOptions, outMP4, problem string) (string, bool) {
	rawPath := opts.Output
	rawFLV := UniqueHonestFLVPath(opts.Output)
	if rawFLV != opts.Output {
		if _, err := os.Lstat(opts.Output); err == nil {
			if rerr := os.Rename(opts.Output, rawFLV); rerr == nil {
				rawPath = rawFLV
			} else if rerr2 := os.Rename(opts.Output, opts.Output+".partial"); rerr2 == nil {
				rawPath = opts.Output + ".partial"
			} else if opts.EmitError != nil {
				opts.EmitError(fmt.Sprintf("Could not preserve misnamed raw capture %s: %s", opts.Output, rerr2.Error()))
			}
		}
	}
	msg := fmt.Sprintf("Converted %s, but %s. Kept the recording %s for repair.", outMP4, problem, rawPath)
	if opts.EmitError != nil {
		opts.EmitError(msg)
	}
	if opts.EmitLog != nil {
		opts.EmitLog(msg)
	}
	return rawPath, false
}
