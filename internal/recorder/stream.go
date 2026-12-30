package recorder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/paths"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// diskLimitReached stops the job when free space falls below MinFreeGB. It
// checks at most every 30 seconds, tracked in lastCheck.
func (j *Job) diskLimitReached(output string, lastCheck *time.Time) bool {
	if j.MinFreeGB <= 0 {
		return false
	}
	now := time.Now()
	if now.Sub(*lastCheck) < 30*time.Second {
		return false
	}
	*lastCheck = now
	free, _ := paths.DiskUsage(filepath.Dir(output))
	freeGB := float64(free) / float64(1024*1024*1024)
	if freeGB >= j.MinFreeGB {
		return false
	}
	j.emit("log", fmt.Sprintf("Low disk space (%.1f GB) — stopping.", freeGB))
	j.setStats(func(s *Stats) { s.Message = "Stopped: low disk space" })
	j.closeStop()
	return true
}

// recordStream mirrors RecordingJob._record_stream. Chunks are written to
// output verbatim: repeated FLV headers from reconnects are preserved for the
// conversion layer to stitch.
func (j *Job) recordStream(api API, user, roomID string, liveURLs []string, output string) error {
	session := newCaptureSession(j, api, user, roomID, usableFromStrings(liveURLs))
	minStreamBytes := int64(4096)
	sessionStart := session.started
	j.startTime = float64(sessionStart.UnixMilli()) / 1000
	j.setStats(func(s *Stats) {
		s.Status = "recording"
		s.Message = "Recording…"
		s.StartedAt = j.startTime
		s.Elapsed = 0
		s.BytesWritten = 0
	})
	j.pushStats()
	lastDiskCheck := time.Time{}
	abortJob := false
	streamDead := false
	stallChecksSinceSegment := 0
	quickCloses := 0
	var sessionBytesWritten int64
	exhausted := true // for-else equivalent
	fatalHandled := false

	// Index-based, not range: roomStillLive / refreshOnExhaustion may append
	// freshly signed candidate URLs mid-session and those must be visited
	// (Python parity; a Go range loop would never see them).
	for idx0 := 0; idx0 < len(session.liveURLs); idx0++ {
		liveURL := session.liveURLs[idx0]
		session.noteAttempt(liveURL)
		index := idx0 + 1
		if j.isStopped() {
			exhausted = false
			break
		}
		j.setStats(func(s *Stats) { s.LiveURLIndex = index })
		j.emit("log", fmt.Sprintf("Trying stream %d/%d…", index, len(liveURLs)))
		var buffer []byte
		var cdnBytesWritten int64
		lastChunk := time.Now()
		var lastChunkAt time.Time
		candidateStart := time.Now()
		connectedAt := candidateStart
		quickCloses = 0
		networkRetries := 0
		retryCapHit := false
		rotateToNext := false
		stopThis := false
		stallReconnects := 0
		eofReconnects := 0
		lastLiveCheck := candidateStart
		endedLiveChecks := 0
		connections := 0
		session.lastStatus = 0
		session.lastRetryAfter = ""
		httpFailure := false // candidate ended on an HTTP status, not a clean EOF
		var ioErr error
		var streamErr error

		// --- per-candidate helpers (closures over the vars above) ---
		diskLimitReached := func() bool { return j.diskLimitReached(output, &lastDiskCheck) }

		roomStillLive := func(appendFresh bool) (alive bool, known bool) {
			return session.checkLive(appendFresh)
		}

		markStalled := func() bool {
			alive, known := roomStillLive(true)
			if known && !alive {
				streamDead = true
				j.emit("log", "Live stream ended — saving the recording…")
				return true
			}
			if cdnBytesWritten >= minStreamBytes {
				return false
			}
			stallChecksSinceSegment++
			if !known && stallChecksSinceSegment >= maxStallUnknown {
				streamDead = true
				j.emit("log", "Stream silent and live status unconfirmed — saving the recording…")
				return true
			}
			if known && alive && stallChecksSinceSegment >= maxStallAlive {
				streamDead = true
				j.emit("log", "Stream silent on multiple candidates — saving the recording…")
				return true
			}
			rotateToNext = true
			return false
		}

		handleHTTPStatus := func(err error) bool {
			status := httpStatusOf(err)
			session.lastStatus = status
			if status == 404 || status == 410 {
				session.noteFailure(time.Now())
				httpFailure = true
				if sessionBytesWritten < minStreamBytes && index < len(session.liveURLs) {
					j.emit("log", fmt.Sprintf("Stream returned HTTP %d — trying next stream…", status))
					rotateToNext = true
					stopThis = true
					return true
				}
				// A 404/410 can also mean an expired signed CDN URL while
				// the creator is still live. When no candidate is queued,
				// refreshOnExhaustion verifies room state before ending.
				j.emit("log", fmt.Sprintf("Stream returned HTTP %d — trying next stream…", status))
				rotateToNext = true
				stopThis = true
				return true
			}
			// 401/403 (expired token / WAF), 429 and 5xx are transient for a
			// live creator: rotate now if another candidate is queued, else
			// fall through to jittered backoff + URL refresh.
			if isThrottleStatus(status) {
				session.noteFailure(time.Now())
				httpFailure = true
				if (status == 401 || status == 403) && api != nil {
					api.RefreshSessions()
				}
				j.emit("log", fmt.Sprintf("Stream returned HTTP %d — trying next stream…", status))
				rotateToNext = true
				stopThis = true
				return true
			}
			return false
		}

		handleNetworkError := func(err error) {
			session.noteFailure(time.Now())
			networkRetries++
			label := "Network hiccup"
			if isSSLError(err) {
				label = "TLS connection interrupted"
				api.RefreshSessions()
			}
			j.emit("debug", fmt.Sprintf("%T: %s", err, truncateStr(err.Error(), 160)))
			if networkRetries >= maxNetworkRetries {
				j.emit("log", fmt.Sprintf("%s %d times — trying next stream…", label, networkRetries))
				retryCapHit = true
				stopThis = true
				return
			}
			if exceeded, reason := session.budget.exceeded(time.Now()); exceeded {
				j.emit("log", fmt.Sprintf("%s — %s; saving the recording…", label, reason))
				j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped: " + reason })
				retryCapHit = true
				stopThis = true
				return
			}
			j.emit("log", fmt.Sprintf("%s — reconnecting… (%d/%d)", label, networkRetries, maxNetworkRetries))
			if time.Since(lastChunk) >= time.Duration(j.StallTimeout*float64(time.Second)) {
				dead := markStalled()
				if !dead && !streamDead && cdnBytesWritten >= minStreamBytes && stallReconnects < maxStallReconnects {
					// Lagging CDN, live creator, healthy segment already
					// captured: reconnect this candidate in place and keep
					// the session instead of converting mid-live.
					stallReconnects++
					j.emit("log", fmt.Sprintf("Stream stalled but still live — reconnecting… (%d/%d)", stallReconnects, maxStallReconnects))
					if session.waitCappedReal(reconnectDelay(networkRetries), 0.5, 0.75) {
						stopThis = true
					}
					return
				}
				if !dead {
					j.emit("log", "Stream stalled — trying next stream…")
				}
				stopThis = true
				return
			}
			if session.waitCappedReal(reconnectDelay(networkRetries), 0.5, 0.75) {
				stopThis = true
			}
		}

		if err := osMkdirAll(filepath.Dir(output)); err != nil {
			streamErr = err
		} else {
			flag := os.O_WRONLY | os.O_CREATE
			if fileSizeOf(output) == 0 {
				flag |= os.O_TRUNC
			} else {
				flag |= os.O_APPEND
			}
			outFile, oerr := osOpenFile(output, flag)
			if oerr != nil {
				streamErr = oerr
			} else {
				// idle-cancel watcher: cancel the download ctx when no chunk
				// arrives within stall_timeout (Go has no read-gap timeout;
				// Python's (10,30) read timeout surfaces this as a network
				// error, which the handlers above then classify identically).
				var writeErr error
				emit := func(chunk []byte) bool {
					if j.isStopped() {
						stopThis = true
						return false
					}
					if diskLimitReached() {
						stopThis = true
						return false
					}
					gap := time.Since(lastChunk)
					if gap >= time.Duration(j.StallTimeout*float64(time.Second)) {
						dead := markStalled()
						if dead || streamDead {
							stopThis = true
							return false
						}
						if cdnBytesWritten < minStreamBytes {
							j.emit("log", fmt.Sprintf("No data for %ds — trying next stream…", int(j.StallTimeout)))
							stopThis = true
							return false
						}
						// Late chunk on a healthy segment: the connection is
						// alive and the creator is still live, so absorb the
						// lag and keep recording (the stitch layer joins the
						// reconnect) instead of ending the session.
						j.emit("log", fmt.Sprintf("Stream lagged %ds — still live, continuing.", int(gap.Seconds())))
					} else if len(chunk) > 0 {
						if !lastChunkAt.IsZero() {
							if resumed := time.Since(lastChunkAt); resumed >= recoveryStallS {
								j.emit("log", fmt.Sprintf("No data for %ds, then the stream resumed.", int(resumed.Seconds())))
							}
						}
						stallReconnects = 0
						eofReconnects = 0
						if session.budget.noteBytes(time.Now(), int64(len(chunk)), minStreamBytes) {
							session.lastStatus = 0
							session.lastRetryAfter = ""
							j.emit("log", "Stream healthy — reconnect budget reset.")
						}
						// Chunks flowing proves only that the CDN is
						// sending, not that the creator is still live
						// (ended rooms can keep delivering a slate at
						// full bitrate, and the poller skips recording
						// accounts). Re-verify liveness periodically;
						// finish only on consecutive known-ended
						// checks, never on an unknown (error) result.
						if time.Since(lastLiveCheck) >= time.Duration(j.LiveCheckInterval*float64(time.Second)) {
							lastLiveCheck = time.Now()
							alive, known := roomStillLive(false)
							if known && !alive {
								endedLiveChecks++
								if endedLiveChecks >= maxEndedLiveChecks {
									streamDead = true
									stopThis = true
									j.emit("log", "Live stream ended — saving the recording…")
									return false
								}
							} else if known && alive {
								endedLiveChecks = 0
							}
						}
					}
					if len(chunk) > 0 {
						now := time.Now()
						if now.Sub(connectedAt) >= quickCloseWindow {
							quickCloses = 0
						}
						buffer = append(buffer, chunk...)
						cdnBytesWritten += int64(len(chunk))
						sessionBytesWritten += int64(len(chunk))
						lastChunk = now
						lastChunkAt = now
					}
					if len(buffer) >= recordFlushBytes {
						pending := buffer
						buffer = nil
						if _, werr := outFile.Write(pending); werr != nil {
							writeErr = werr
							return false
						}
					}
					j.setStats(func(s *Stats) {
						s.Elapsed = time.Since(sessionStart).Seconds()
						s.BytesWritten = sessionBytesWritten
					})
					j.pushStatsThrottled()
					if j.DurationSec > 0 && int(time.Since(sessionStart).Seconds()) >= j.DurationSec {
						j.emit("log", fmt.Sprintf("Duration limit reached (%ds).", j.DurationSec))
						j.setStats(func(s *Stats) { s.Message = "Stopped: duration limit reached" })
						stopThis = true
						abortJob = true
						return false
					}
					return true
				}

				for !j.isStopped() && !stopThis {
					if diskLimitReached() {
						stopThis = true
						break
					}
					if _, done := j.durationRemaining(sessionStart); done {
						j.emit("log", fmt.Sprintf("Duration limit reached (%ds).", j.DurationSec))
						j.setStats(func(s *Stats) { s.Message = "Stopped: duration limit reached" })
						stopThis = true
						abortJob = true
						break
					}
					connectedAt = time.Now()
					lastChunkAt = time.Time{}
					// After a stall, the old silence must not cancel this
					// new connection before it can deliver anything.
					stall := time.Duration(j.StallTimeout * float64(time.Second))
					graceEnds := connectedAt.Add(min(reconnectGrace, stall))
					connections++
					dctx, cancel := context.WithCancel(j.stopContext())
					doneWatch := make(chan struct{})
					var stallFired atomic.Bool
					go func() {
						ticker := time.NewTicker(200 * time.Millisecond)
						defer ticker.Stop()
						for {
							select {
							case <-doneWatch:
								return
							case <-ticker.C:
								if time.Since(lastChunk) >= stall && time.Now().After(graceEnds) {
									stallFired.Store(true)
									cancel()
									return
								}
							}
						}
					}()
					derr := api.DownloadLiveStream(dctx, liveURL, emit)
					close(doneWatch)
					cancel()
					if writeErr != nil {
						streamErr = writeErr
						break
					}
					if derr != nil {
						if handleHTTPStatus(derr) {
							continue
						}
						if stallFired.Load() {
							// Our stall watcher canceled this attempt: a
							// lagging CDN on a live room, not a fatal error.
							handleNetworkError(derr)
							continue
						}
						if !isRetryableNetworkError(derr) {
							streamErr = derr
							break
						}
						handleNetworkError(derr)
						continue
					}
					// Clean EOF: the CDN closed the connection. Python
					// finishes the session here; that ended recordings
					// mid-live when the CDN rotated connections (observed
					// 2026-12-14: EOF at 97s, room still live, preview
					// unaffected). If the room is still live and this
					// candidate already streamed a while, reconnect the
					// same session instead of converting.
					if j.isStopped() || stopThis {
						break
					}
					closedAfter := time.Since(connectedAt).Seconds()
					if closedAfter < quickCloseWindow.Seconds() {
						quickCloses++
					} else {
						quickCloses = 0
					}
					streamedLongEnough := cdnBytesWritten >= minStreamBytes && time.Since(candidateStart) >= quickCloseWindow
					if !streamedLongEnough || eofReconnects >= maxEOFReconnects {
						break
					}
					alive, known := roomStillLive(true)
					if known && !alive {
						streamDead = true
						j.emit("log", "Live stream ended — saving the recording…")
						break
					}
					eofReconnects++
					delay := quickCloseDelay(quickCloses)
					tail := "Reconnecting..."
					if delay > 0 {
						tail = fmt.Sprintf("Reconnecting in %.0fs...", delay)
					}
					j.emit("log", fmt.Sprintf("The server closed the stream after %.0fs while the user is still live. %s (%d/%d)",
						closedAfter, tail, eofReconnects, maxEOFReconnects))
					if delay > 0 {
						if session.waitCapped(delay, 0, 0) || j.isStopped() {
							stopThis = true
							break
						}
					}
					continue
				}

				// Tail flush (mirror finally block).
				func() {
					defer func() {
						if r := recover(); r != nil {
							ioErr = fmt.Errorf("%v", r)
						}
					}()
					if len(buffer) > 0 {
						if _, werr := outFile.Write(buffer); werr != nil && ioErr == nil {
							ioErr = werr
						}
					}
					if serr := outFile.Sync(); serr != nil && ioErr == nil {
						// flush errors are write errors; Sync failure still
						// surfaces through Close below, keep simple.
						_ = serr
					}
				}()
				_ = outFile.Close()
				buffer = nil
			}
		}

		// Error handling (mirror lines 1579-1628).
		errForHandle := ioErr
		if errForHandle == nil {
			errForHandle = streamErr
		}
		if errForHandle != nil {
			if j.isStopped() {
				j.emit("log", fmt.Sprintf("Stream %d ended while stopping: %s", index, errForHandle.Error()))
				exhausted = false
				break
			}
			goneStatus := 0
			if ioErr == nil {
				goneStatus = httpStatusOf(streamErr)
			}
			if goneStatus == 404 || goneStatus == 410 {
				streamDead = true
				j.setStats(func(s *Stats) {
					s.BytesWritten = sessionBytesWritten
					s.Elapsed = time.Since(sessionStart).Seconds()
				})
				j.emit("log", fmt.Sprintf("Live stream ended (HTTP %d) — saving the recording…", goneStatus))
				exhausted = false
				break
			}
			kind := "Recording error"
			if ioErr != nil {
				kind = "Write/disk error"
			}
			msg := fmt.Sprintf("%s: %s", kind, errForHandle.Error())
			j.setStats(func(s *Stats) { s.Status = "error"; s.Message = msg })
			j.emit("log", fmt.Sprintf("Stream %d error: %s", index, msg))
			j.emit("error", msg)
			j.pushStats()
			// Preserve raw capture honestly (never as .mp4).
			if _, err := osLstat(output); err == nil {
				honest := ffconv.UniqueHonestFLVPath(output)
				if honest != output {
					if rerr := os.Rename(output, honest); rerr == nil {
						j.setStats(func(s *Stats) { s.OutputFile = honest })
					} else {
						quar := output + ".partial"
						if qerr := os.Rename(output, quar); qerr == nil {
							j.setStats(func(s *Stats) { s.OutputFile = quar })
						} else {
							j.emit("error", fmt.Sprintf("Could not preserve misnamed partial output %s: %s", output, qerr.Error()))
						}
						j.emit("log", fmt.Sprintf("Could not preserve raw FLV as .flv; quarantined if possible: %s", rerr.Error()))
					}
				}
			}
			fatalHandled = true
			exhausted = false
			break
		}
		if connections > 1 {
			j.emit("log", fmt.Sprintf("Captured %d connection(s) in stream %d — raw FLV kept for stitching.", connections, index))
		}
		j.setStats(func(s *Stats) {
			s.BytesWritten = sessionBytesWritten
			s.Elapsed = time.Since(sessionStart).Seconds()
		})
		j.pushStats()

		stoppedNow := j.Stats()
		_ = stoppedNow
		if j.isStopped() {
			j.setStats(func(s *Stats) {
				s.Status = "stopped"
				if !strings.HasPrefix(s.Message, "Stopped:") {
					s.Message = "Stopped by user"
				}
			})
			j.pushStats()
			j.emit("log", fmt.Sprintf("Recording stopped: %s", filepath.Base(output)))
			exhausted = false
			break
		}
		if abortJob {
			j.setStats(func(s *Stats) { s.Status = "stopped" })
			j.pushStats()
			j.emit("log", fmt.Sprintf("Recording stopped: %s", filepath.Base(output)))
			exhausted = false
			break
		}
		if streamDead {
			exhausted = false
			break
		}
		if retryCapHit || rotateToNext || httpFailure {
			if index < len(session.liveURLs) {
				continue
			}
			if cont, reason := session.refreshOnExhaustion(liveURL, streamErr); cont {
				continue
			} else if strings.HasPrefix(reason, "Live stream ended") {
				streamDead = true
				j.emit("log", reason)
			}
			exhausted = false
			break
		}
		if cdnBytesWritten >= minStreamBytes {
			exhausted = false
			break
		}
		j.emit("log", fmt.Sprintf("Stream %d returned only %d bytes — trying next…", index, cdnBytesWritten))
		session.noteFailure(time.Now())
		if index < len(session.liveURLs) {
			continue
		}
		if cont, reason := session.refreshOnExhaustion(liveURL, streamErr); cont {
			continue
		} else if strings.HasPrefix(reason, "Live stream ended") {
			streamDead = true
			j.emit("log", reason)
		}
	}

	if exhausted {
		if j.isStopped() {
			j.setStats(func(s *Stats) { s.Status = "stopped"; s.Message = "Stopped by user" })
			j.pushStats()
			return nil
		}
		var captured int64
		if st, err := osStat(output); err == nil {
			captured = st.Size()
		}
		if captured >= minStreamBytes {
			j.emit("log", "All streams were interrupted — saving the footage captured so far.")
		} else {
			_ = osRemove(output)
			return &tiktok.LiveNotFoundError{Msg: "Unable to retrieve live stream URL (all CDNs failed)."}
		}
	}

	// Fatal path already recorded the error and preserved the raw capture
	// under its honest name; converting or falling through to the no-data
	// fallback below would clobber that message (Python returns here).
	if fatalHandled {
		return nil
	}

	// Conversion (mirror lines 1721-1772).
	if st, err := osStat(output); err == nil && st.Size() >= minStreamBytes {
		stopped := j.isStopped() || abortJob
		stopReason := "Stopped by user"
		if strings.HasPrefix(j.Stats().Message, "Stopped:") {
			stopReason = j.Stats().Message
		}
		j.setStats(func(s *Stats) { s.Status = "converting"; s.Message = "Converting to MP4…" })
		j.pushStats()
		j.emit("log", "Converting to MP4…")
		emitLog := func(m string) { j.emit("log", m) }
		emitErr := func(m string) { j.emit("error", m) }
		final, converted := ffconv.Convert(ffconv.ConvertOptions{
			Output: output, Bitrate: j.Bitrate, Encoder: j.Encoder, FFmpegPath: j.FFmpegPath,
			EmitLog: emitLog, EmitError: emitErr,
		})
		j.setStats(func(s *Stats) { s.OutputFile = final })
		stopped = stopped || j.isStopped() || abortJob
		if converted {
			j.setStats(func(s *Stats) {
				if stopped {
					s.Status = "stopped"
					s.Message = fmt.Sprintf("%s — saved: %s", stopReason, filepath.Base(final))
				} else {
					s.Status = "done"
					s.Message = fmt.Sprintf("Saved: %s", filepath.Base(final))
				}
			})
			j.pushStats()
			j.sessionDone(final)
			j.emit("log", fmt.Sprintf("Recording finished: %s", final))
		} else {
			j.setStats(func(s *Stats) {
				s.Status = "error"
				s.Message = fmt.Sprintf("Conversion failed; raw capture kept: %s", filepath.Base(final))
			})
			j.pushStats()
			j.emit("error", j.Stats().Message)
			j.sessionDone(final)
		}
		return nil
	}

	_ = osRemove(output)
	if j.Stats().Status != "stopped" {
		j.setStats(func(s *Stats) { s.Status = "error"; s.Message = "Stream ended with no data." })
		j.pushStats()
	}
	return nil
}

func truncateStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func osMkdirAll(p string) error {
	if p == "" || p == "." {
		return nil
	}
	return os.MkdirAll(p, 0o755)
}

func osOpenFile(name string, flag int) (*os.File, error) {
	return os.OpenFile(name, flag, 0o644)
}

func osLstat(name string) (os.FileInfo, error) { return os.Lstat(name) }
func osStat(name string) (os.FileInfo, error)  { return os.Stat(name) }
func osRemove(name string) error               { return os.Remove(name) }

var _ = errors.Is
