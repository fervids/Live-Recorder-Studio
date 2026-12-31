package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

const hlsReadTimeoutMicros = 15_000_000 // 15s, matching upstream video_management.download_hls_stream

var errDurationReached = errors.New("duration limit reached")

// hlsInputArgs returns FFmpeg input options for an HLS playlist: an HTTP read
// timeout plus the media profile's User-Agent/Referer/Origin. Session cookies
// are never sent to the CDN (cookies stay scoped to TikTok hosts).
func hlsInputArgs(rawURL string) []string {
	headers := fingerprint.DefaultProfile().HeadersFor(fingerprint.KindMedia, rawURL, "")
	ua := headers["User-Agent"]
	delete(headers, "User-Agent")
	if headers["Origin"] == "" {
		if origin := fingerprint.Origin(headers["Referer"]); origin != "" {
			headers["Origin"] = origin
		}
	}
	args := []string{"-rw_timeout", strconv.Itoa(hlsReadTimeoutMicros)}
	if ua != "" {
		args = append(args, "-user_agent", ua)
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		if strings.EqualFold(k, "Cookie") || headers[k] == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var hdr strings.Builder
	for _, k := range keys {
		hdr.WriteString(k)
		hdr.WriteString(": ")
		hdr.WriteString(headers[k])
		hdr.WriteString("\r\n")
	}
	if hdr.Len() > 0 {
		hdr.WriteString("\r\n")
		args = append(args, "-headers", hdr.String())
	}
	return args
}

// hlsFFmpegArgs builds the full FFmpeg command for one HLS capture attempt.
// remaining <= 0 means no session duration limit.
func hlsFFmpegArgs(rawURL, attemptOut string, remaining float64) []string {
	args := []string{"-hide_banner", "-loglevel", "warning"}
	args = append(args, hlsInputArgs(rawURL)...)
	args = append(args, "-i", rawURL, "-c", "copy", "-f", "flv")
	if remaining > 0 {
		args = append(args, "-t", strconv.FormatFloat(remaining, 'f', 3, 64))
	}
	return append(args, "-y", attemptOut)
}

// recordHLS captures an HLS playlist with ffmpeg, appending raw connection FLV
// bytes to output so the conversion layer stitches the connections. Stopping
// sends "q" to ffmpeg so the file is finalised instead of being killed mid-write.
//
// For long sessions, transient ffmpeg/CDN failures (403/404/410/429/5xx,
// expired playlist URLs, network blips) retry with jittered, rate-limit-aware
// backoff and refresh fresh candidates via ResolveStream while the creator is
// still live. Each attempt writes a private temporary FLV that is appended
// verbatim to the main output; repeated FLV headers are left for the stitcher.
func (j *Job) recordHLS(ctx context.Context, api API, user, roomID string, liveURLs []string, output string) error {
	session := newCaptureSession(j, api, user, roomID, usableFromStrings(liveURLs))
	if len(session.liveURLs) == 0 {
		return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL (no HLS data captured)."}
	}
	attemptOut := output + ".hls-part.flv"
	defer os.Remove(attemptOut)
	sessionStart := session.started
	j.setStats(func(s *Stats) { s.StartedAt = float64(sessionStart.UnixMilli()) / 1000 })
	var totalBytes int64
	endedChecks := 0

	finishStopped := func() error {
		stopped := j.isStopped() || strings.HasPrefix(j.Stats().Message, "Stopped:")
		return j.finishHLSCapture(output, stopped)
	}

	for idx0 := 0; idx0 < len(session.liveURLs); idx0++ {
		if j.isStopped() {
			return j.finishHLSCapture(output, true)
		}
		if _, done := j.durationRemaining(sessionStart); done {
			j.emit("log", fmt.Sprintf("Duration limit reached (%ds).", j.DurationSec))
			j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped: duration limit reached" })
			return j.finishHLSCapture(output, true)
		}
		rawURL := session.liveURLs[idx0]
		session.noteAttempt(rawURL)
		session.lastStatus = 0
		session.lastRetryAfter = ""
		index := idx0 + 1
		j.setStats(func(s *Stats) {
			s.Status = "recording"
			s.Message = "Recording…"
			s.LiveURLIndex = index
			s.LiveURLTotal = len(session.liveURLs)
			s.Elapsed = time.Since(sessionStart).Seconds()
			s.BytesWritten = totalBytes
		})
		j.emit("log", fmt.Sprintf("Capturing HLS stream %d/%d…", index, len(session.liveURLs)))

		// Each ffmpeg run writes a fresh temporary FLV so an upstream error
		// cannot overwrite footage captured earlier; its bytes are appended
		// verbatim to output so the conversion layer stitches the connections
		// (including duplicate FLV headers), letting a multi-hour live survive
		// playlist/URL expiration and reconnects.
		_ = os.Remove(attemptOut)
		attemptStart := time.Now()
		runErr, stderr, _ := j.runHLSAttempt(ctx, rawURL, attemptOut, totalBytes, sessionStart)

		var appended int64
		var flushErr error
		if fileSizeOf(attemptOut) >= minStreamBytes {
			appended, flushErr = j.saveHLSAttempt(output, attemptOut)
		}
		_ = os.Remove(attemptOut)
		if flushErr != nil {
			j.emit("error", "Could not append HLS capture: "+flushErr.Error())
			if totalBytes > 0 || appended > 0 {
				return finishStopped()
			}
			return flushErr
		}
		totalBytes += appended
		j.setStats(func(s *Stats) {
			s.Elapsed = time.Since(sessionStart).Seconds()
			s.BytesWritten = totalBytes
		})

		if appended >= minStreamBytes {
			// A long healthy attempt restores the consecutive-failure budget.
			session.budget.noteBytes(attemptStart, appended, minStreamBytes)
			if session.budget.noteBytes(time.Now(), 0, minStreamBytes) {
				session.lastStatus = 0
				session.lastRetryAfter = ""
				j.emit("log", "HLS stream healthy — reconnect budget reset.")
			}
		}
		if j.isStopped() {
			return j.finishHLSCapture(output, true)
		}
		if errors.Is(runErr, errDurationReached) {
			j.emit("log", fmt.Sprintf("Duration limit reached (%ds).", j.DurationSec))
			j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped: duration limit reached" })
			return j.finishHLSCapture(output, true)
		}
		if runErr == nil {
			// ffmpeg exited cleanly (the live ended or the duration limit was
			// reached). With usable footage this is a finished capture; an
			// empty run is treated like an expired playlist and refreshed.
			if totalBytes >= minStreamBytes {
				return j.finishHLSCapture(output, false)
			}
			runErr = fmt.Errorf("HLS playlist yielded no data")
		}
		if strings.Contains(runErr.Error(), ffconv.MissingFFmpegMessage) {
			// Missing binary is a configuration error, not a transient CDN blip.
			if totalBytes >= minStreamBytes {
				return j.finishHLSCapture(output, false)
			}
			return runErr
		}

		status := hlsFailureStatus(stderr)
		session.lastStatus = status
		session.noteFailure(time.Now())

		if exceeded, reason := session.budget.exceeded(time.Now()); exceeded {
			j.emit("log", "HLS reconnect budget exhausted — saving the recording…")
			j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped: " + reason })
			return j.finishHLSCapture(output, true)
		}

		// Confirm the live really ended before giving up on 404/410 or
		// repeated failures. Two consecutive known-ended checks avoid
		// ending a live recording on one glitchy room-info response.
		if status == 404 || status == 410 || session.budget.consecutive >= 2 {
			alive, known := session.checkLive(false)
			if known && !alive {
				endedChecks++
				if endedChecks >= maxEndedLiveChecks {
					j.emit("log", "Live stream ended — saving the recording…")
					return j.finishHLSCapture(output, false)
				}
			} else if known && alive {
				endedChecks = 0
			}
		}

		if index < len(session.liveURLs) {
			if isThrottleStatus(status) {
				delay := refreshBackoff(session.budget.consecutive, true, session.lastRetryAfter)
				session.lastRetryAfter = ""
				j.emit("log", fmt.Sprintf("HLS returned HTTP %d — backing off %.1fs and trying next stream…", status, delay))
				if session.waitCapped(delay, 0.25, 0.75) {
					return j.finishHLSCapture(output, true)
				}
			}
			continue
		}
		cont, reason := session.refreshOnExhaustion(rawURL, nil)
		if !cont {
			if strings.HasPrefix(reason, "Live stream ended") {
				j.emit("log", reason)
				return j.finishHLSCapture(output, false)
			}
			return finishStopped()
		}
		endedChecks = 0
	}

	return finishStopped()
}

// runHLSAttempt runs a single ffmpeg capture into attemptOut and reports its
// error, stderr, and whether the job was stopped gracefully. baseBytes and
// sessionStart keep progress reporting cumulative across retries.
func (j *Job) runHLSAttempt(ctx context.Context, rawURL, attemptOut string, baseBytes int64, sessionStart time.Time) (error, string, bool) {
	remaining := 0.0
	if j.DurationSec > 0 {
		var done bool
		remaining, done = j.durationRemaining(sessionStart)
		if done {
			return errDurationReached, "", false
		}
	}
	ffmpeg := ffconv.ResolveFFmpeg(j.FFmpegPath)
	args := hlsFFmpegArgs(rawURL, attemptOut, remaining)

	cmd := exec.Command(ffmpeg, args...)
	cmd.SysProcAttr = noWindowAttrs()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err, "", false
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		low := strings.ToLower(err.Error())
		if errors.Is(err, exec.ErrNotFound) ||
			strings.Contains(low, "file not found") ||
			strings.Contains(low, "no such file") ||
			strings.Contains(low, "cannot find the file") {
			return fmt.Errorf("ffmpeg could not be launched: %s", ffconv.MissingFFmpegMessage), "", false
		}
		return err, "", false
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var lastDiskCheck time.Time
	var runErr error
	gracefulStop := false
loop:
	for {
		select {
		case runErr = <-done:
			break loop
		case <-j.stopCh:
			gracefulStop = true
			_, _ = io.WriteString(stdin, "q\n")
			select {
			case runErr = <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				runErr = <-done
			}
			break loop
		case <-ctx.Done():
			if j.isStopped() {
				// stopContext cancellation accompanies stopCh; finalise
				// the FLV gracefully instead of killing ffmpeg mid-write.
				gracefulStop = true
				_, _ = io.WriteString(stdin, "q\n")
				select {
				case runErr = <-done:
				case <-time.After(5 * time.Second):
					_ = cmd.Process.Kill()
					runErr = <-done
				}
			} else {
				_ = cmd.Process.Kill()
				runErr = <-done
			}
			break loop
		case <-ticker.C:
			if j.diskLimitReached(attemptOut, &lastDiskCheck) {
				continue // the closed stopCh ends this capture gracefully
			}
			j.setStats(func(s *Stats) {
				s.Elapsed = time.Since(sessionStart).Seconds()
				s.BytesWritten = baseBytes + fileSizeOf(attemptOut)
			})
			j.pushStatsThrottled()
		}
	}
	_ = stdin.Close()

	if runErr != nil && !j.isStopped() {
		detail := strings.TrimSpace(stderr.String())
		if len(detail) > 300 {
			detail = detail[len(detail)-300:]
		}
		if detail != "" {
			return fmt.Errorf("HLS capture failed: %s", detail), stderr.String(), gracefulStop
		}
		return fmt.Errorf("HLS capture failed: %v", runErr), stderr.String(), gracefulStop
	}
	return nil, stderr.String(), gracefulStop
}

// saveHLSAttempt adds one attempt to output. If that fails (disk full), output
// is cut back to its earlier footage and the attempt is kept beside it.
func (j *Job) saveHLSAttempt(output, attempt string) (int64, error) {
	before := fileSizeOf(output)
	n, err := appendHLSAttemptFLV(output, attempt)
	if err == nil {
		return n, nil
	}
	_ = os.Truncate(output, before)
	kept := ffconv.Renamed(output, fmt.Sprintf("_part%d.flv", time.Now().UnixMilli()))
	if rerr := os.Rename(attempt, kept); rerr == nil {
		j.emit("log", "Kept the unsaved footage as "+filepathBase(kept))
	}
	return 0, err
}

// appendHLSAttemptFLV appends one completed ffmpeg FLV attempt to output
// verbatim. Repeated FLV headers are preserved for the stitching layer; a
// non-FLV attempt is discarded without touching output. It returns the number
// of bytes appended.
func appendHLSAttemptFLV(output, attempt string) (int64, error) {
	in, err := os.Open(attempt)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return 0, err
	}
	defer out.Close()

	buf := make([]byte, 256*1024)
	var written int64
	first := true
	for {
		n, rerr := in.Read(buf)
		if n > 0 {
			data := buf[:n]
			if first {
				first = false
				if len(data) < 3 || string(data[:3]) != "FLV" {
					// ffmpeg produced output that is not FLV (e.g. an error
					// message or truncated header): discard it.
					return 0, nil
				}
			}
			w, werr := out.Write(data)
			written += int64(w)
			if werr != nil {
				return written, werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return written, rerr
		}
	}
	if err := out.Sync(); err != nil {
		return written, err
	}
	return written, nil
}

// finishHLSCapture converts a valid FLV intermediate to MP4 (or cleans up an
// empty file), preserving the same status/session semantics as recordStream.
func (j *Job) finishHLSCapture(output string, stopped bool) error {
	if st, err := osStat(output); err != nil || st.Size() < minStreamBytes {
		_ = osRemove(output)
		if !stopped {
			j.setStats(func(s *Stats) { s.Status = "error"; s.Message = "Stream ended with no data." })
			return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL (no HLS data captured)."}
		}
		msg := "Stopped by user"
		if cur := j.Stats().Message; strings.HasPrefix(cur, "Stopped:") {
			msg = cur
		}
		j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = msg })
		return nil
	}
	stopped = stopped || j.isStopped()
	stopReason := "Stopped by user"
	if strings.HasPrefix(j.Stats().Message, "Stopped:") {
		stopReason = j.Stats().Message
	}
	j.setStats(func(s *Stats) { s.Status = "converting"; s.Message = "Converting to MP4…" })
	j.pushStats()
	j.emit("log", "Converting to MP4…")
	final, converted := ffconv.Convert(ffconv.ConvertOptions{
		Output: output, Bitrate: j.Bitrate, Encoder: j.Encoder, FFmpegPath: j.FFmpegPath,
		EmitLog:   func(m string) { j.emit("log", m) },
		EmitError: func(m string) { j.emit("error", m) },
	})
	j.setStats(func(s *Stats) { s.OutputFile = final })
	stopped = stopped || j.isStopped()
	if converted {
		j.setStats(func(s *Stats) {
			if stopped {
				s.Status = "stopped"
				s.Message = fmt.Sprintf("%s — saved: %s", stopReason, filepathBase(final))
			} else {
				s.Status = "done"
				s.Message = fmt.Sprintf("Saved: %s", filepathBase(final))
			}
		})
		j.pushStats()
		j.sessionDone(final)
		j.emit("log", fmt.Sprintf("Recording finished: %s", final))
	} else {
		j.setStats(func(s *Stats) {
			s.Status = "error"
			s.Message = fmt.Sprintf("Conversion failed; raw capture kept: %s", filepathBase(final))
		})
		j.pushStats()
		j.emit("error", j.Stats().Message)
		j.sessionDone(final)
	}
	return nil
}

func fileSizeOf(path string) int64 {
	if st, err := osStat(path); err == nil {
		return st.Size()
	}
	return 0
}

func filepathBase(path string) string {
	if i := strings.LastIndexAny(path, `/\`); i >= 0 {
		return path[i+1:]
	}
	return path
}
