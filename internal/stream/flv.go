package stream

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
)

// flvTagCounter counts complete FLV tags in normalizer output. Go's
// recorder.FlvTimestampNormalizer does not export its tag count (Python's
// pipe_flv reads normalizer.tag_count for its progress test), so the
// emitted bytes are counted here instead: header (9) + PreviousTagSize (4)
// are skipped once, then each 11+size+4 tag increments the total.
// Passthrough (non-FLV) output counts zero tags, matching Python where
// the passthrough path never increments tag_count.
type flvTagCounter struct {
	buf         []byte
	headerDone  bool
	passthrough bool
	total       int
}

func (c *flvTagCounter) observe(out []byte) {
	if len(out) == 0 {
		return
	}
	c.buf = append(c.buf, out...)
	if !c.headerDone {
		if c.passthrough {
			c.buf = c.buf[:0]
			return
		}
		if len(c.buf) < 3 {
			return
		}
		if string(c.buf[:3]) != "FLV" {
			c.passthrough = true
			c.buf = c.buf[:0]
			return
		}
		if len(c.buf) < 13 {
			return // 9-byte header + 4-byte PreviousTagSize, split across feeds
		}
		c.buf = c.buf[13:]
		c.headerDone = true
	}
	for len(c.buf) >= 11 {
		size := int(c.buf[1])<<16 | int(c.buf[2])<<8 | int(c.buf[3])
		total := 11 + size + 4
		if len(c.buf) < total {
			break
		}
		c.buf = c.buf[total:]
		c.total++
	}
}

// PipeFLV streams FLV bytes from url to write until stopped, mirroring
// pipe_flv (stream.py:612-745) with normalize=True throughout:
//
//   - one recorder.FlvTimestampNormalizer spans every reconnect attempt,
//     so spliced timestamps form one continuous timeline; onSplice is
//     invoked with the running splice count whenever it increases (Go's
//     normalizer has no callback setter, so Splices() is polled after
//     each Feed/Finish - same observable sequence as Python's callback);
//   - a CDN connection ending on its own is reopened transparently when
//     reconnect is set, keeping the same normalizer;
//   - TLS transport failures are retried with bounded exponential backoff
//     even when reconnect is false, and invalidate the media sessions;
//     consecutive empty attempts (no new FLV tag) are capped at
//     defaultMaxFailures so an offline account cannot loop forever;
//   - shouldStop is honoured between chunks, during backoff, and (via
//     request cancellation) while a read is blocked;
//   - a transport failure through a configured proxy is retried once
//     directly (see safeGet).
//
// A write error is a client hangup and is returned immediately. When
// retries are exhausted the last transport/HTTP error is returned for the
// server to log (Python swallows it after the cap; Go callers log it).
// Clean EOF without reconnect, and any stop, return nil.
func (f *Fetcher) PipeFLV(ctx context.Context, url string, write func([]byte) error, shouldStop func() bool, onSplice func(int), reconnect bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if write == nil {
		return errors.New("stream: nil write callback")
	}
	normalizer := recorder.NewFlvTimestampNormalizer()
	counter := &flvTagCounter{}
	lastSplice := 0
	notifySplices := func() {
		for lastSplice < normalizer.Splices() {
			lastSplice++
			if onSplice != nil {
				onSplice(lastSplice)
			}
		}
	}
	emit := func(data []byte) error {
		if len(data) == 0 {
			return nil
		}
		// Any write failure means the browser is gone; it is never an
		// upstream condition and must not be retried.
		return write(data)
	}

	failures := 0
	tlsFailures := 0
	var lastErr error
	for {
		if isStopped(ctx, shouldStop) {
			return nil
		}
		tagsBefore := counter.total
		tlsError := false

		attemptCtx, cancel := context.WithCancel(ctx)
		stopWatcher := startStopWatcher(ctx, cancel, shouldStop)
		resp, _, err := f.safeGet(attemptCtx, url, false, f.requestHeaders(url))
		if err == nil {
			if serr := statusError(resp.StatusCode, url); serr != nil {
				err = serr // mirror raise_for_status()
			} else {
				buf := make([]byte, flvChunkSize)
				var readErr error
				stoppedMid := false
				for {
					if isStopped(ctx, shouldStop) {
						stoppedMid = true
						break
					}
					n, rerr := resp.Body.Read(buf)
					if n > 0 {
						fixed := normalizer.Feed(buf[:n])
						notifySplices()
						counter.observe(fixed)
						if len(fixed) > 0 {
							if werr := emit(fixed); werr != nil {
								resp.Body.Close()
								stopWatcher()
								cancel()
								return werr
							}
						}
					}
					if rerr == io.EOF {
						break
					}
					if rerr != nil {
						readErr = rerr
						break
					}
				}
				if stoppedMid || isStopped(ctx, shouldStop) {
					resp.Body.Close()
					stopWatcher()
					cancel()
					return nil
				}
				if readErr != nil {
					// A TLS alert mid-stream is an upstream blip, not a
					// clean EOF: retry on the same normalizer below.
					if isTLSError(readErr) {
						tlsError = true
					}
					lastErr = readErr
				}
				tail := normalizer.Finish()
				notifySplices()
				counter.observe(tail)
				if len(tail) > 0 {
					if werr := emit(tail); werr != nil {
						resp.Body.Close()
						stopWatcher()
						cancel()
						return werr
					}
				}
			}
		}
		if resp != nil {
			resp.Body.Close()
		}
		stopWatcher()
		cancel()

		if err != nil {
			if isStopped(ctx, shouldStop) {
				return nil
			}
			if isTLSError(err) {
				tlsError = true
			}
			lastErr = err
		}
		if tlsError {
			f.invalidateSessions()
		}

		// Bytes without a new tag (e.g. an FLV header from a stream that
		// already ended) are not progress: don't spin forever on them.
		progressed := counter.total > tagsBefore
		var delay time.Duration
		if tlsError {
			tlsFailures++
			if tlsFailures >= defaultMaxFailures {
				return lastErr
			}
			delay = retryDelayFor(tlsFailures)
		} else if progressed {
			failures = 0
			tlsFailures = 0
			lastErr = nil
			delay = flvRetryDelay
		} else {
			failures++
			tlsFailures = 0
			if failures >= defaultMaxFailures {
				return lastErr
			}
			delay = cappedBackoff(flvRetryDelay, failures)
		}

		// TLS blips are retried even without reconnect; ordinary clean
		// EOFs keep the previous (single-attempt) behaviour.
		if !reconnect && !tlsError {
			return lastErr
		}
		if !waitForRetry(ctx, shouldStop, delay) {
			return nil
		}
	}
}
