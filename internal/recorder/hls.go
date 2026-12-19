package recorder

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// recordHLS captures an HLS playlist with ffmpeg, writing the same FLV
// intermediate the byte-level recorder uses so the existing conversion and
// sidecar steps stay unchanged. Stopping sends "q" to ffmpeg so the file is
// finalised instead of being killed mid-write.
func (j *Job) recordHLS(ctx context.Context, rawURL, output string) error {
	ffmpeg := ffconv.ResolveFFmpeg(j.FFmpegPath)
	args := []string{"-hide_banner", "-loglevel", "warning", "-i", rawURL, "-c", "copy", "-f", "flv"}
	if j.DurationSec > 0 {
		args = append(args, "-t", strconv.Itoa(j.DurationSec))
	}
	args = append(args, "-y", output)

	cmd := exec.Command(ffmpeg, args...)
	cmd.SysProcAttr = noWindowAttrs()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		if strings.Contains(strings.ToLower(err.Error()), "file not found") ||
			strings.Contains(strings.ToLower(err.Error()), "no such file") {
			return fmt.Errorf("ffmpeg could not be launched: %s", ffconv.MissingFFmpegMessage)
		}
		return err
	}

	j.setStats(func(s *Stats) { s.Status = "recording" })
	j.emit("log", "Capturing HLS stream…")
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var runErr error
loop:
	for {
		select {
		case runErr = <-done:
			break loop
		case <-j.stopCh:
			_, _ = io.WriteString(stdin, "q\n")
			select {
			case runErr = <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				runErr = <-done
			}
			break loop
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			runErr = <-done
			break loop
		case <-ticker.C:
			j.setStats(func(s *Stats) {
				s.Elapsed = time.Since(started).Seconds()
				if st, e := os.Stat(output); e == nil {
					s.BytesWritten = st.Size()
				}
			})
			j.pushStatsThrottled()
		}
	}
	_ = stdin.Close()

	if runErr != nil {
		if j.isStopped() {
			return nil
		}
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 300 {
			detail = detail[len(detail)-300:]
		}
		if detail != "" {
			return fmt.Errorf("HLS capture failed: %s", detail)
		}
		return fmt.Errorf("HLS capture failed: %v", runErr)
	}
	if st, e := os.Stat(output); e != nil || st.Size() < minStreamBytes {
		_ = os.Remove(output)
		return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL (no HLS data captured)."}
	}
	return nil
}
