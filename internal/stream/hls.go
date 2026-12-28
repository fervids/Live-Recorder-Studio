package stream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// pythonQuote mirrors urllib.parse.quote: unreserved bytes
// (A-Za-z0-9_.-~) pass through, everything else becomes %XX (uppercase).
// keepSlash mirrors quote's default safe="/" for the username segment;
// playlist absolute URLs use safe="" (stream.py:811).
func pythonQuote(s string, keepSlash bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreservedByte(c) || (keepSlash && c == '/') {
			b.WriteByte(c)
		} else {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0x0F])
		}
	}
	return b.String()
}

func isUnreservedByte(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	case c == '_' || c == '.' || c == '-' || c == '~':
		return true
	}
	return false
}

var uriAttrRe = regexp.MustCompile(`URI="([^"]+)"`)

// splitPlaylistLines mirrors str.splitlines() for playlist text (LF/CRLF
// line endings; Python also splits on rarer boundaries that playlists do
// not contain).
func splitPlaylistLines(text string) []string {
	if text == "" {
		return nil
	}
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	parts := strings.Split(norm, "\n")
	if strings.HasSuffix(norm, "\n") && len(parts) > 0 {
		parts = parts[:len(parts)-1] // splitlines drops the trailing empty
	}
	return parts
}

// rewritePlaylist mirrors the proxied() closure and line loop in
// fetch_playlist (stream.py:809-829): relative references resolve against
// the final (post-redirect) URL, # lines only have their URI="..."
// attributes rewritten, and other non-empty lines are proxied whole.
func rewritePlaylist(text, finalURL, username string, q int) string {
	proxied := func(target string) string {
		absolute := resolveURL(finalURL, target)
		return "/hls/" + pythonQuote(username, true) + "/asset?q=" + itoa(q) + "&u=" + pythonQuote(absolute, false)
	}
	lines := splitPlaylistLines(text)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		stripped := strings.TrimSpace(line)
		if stripped == "" {
			out = append(out, line)
			continue
		}
		if strings.HasPrefix(stripped, "#") {
			out = append(out, uriAttrRe.ReplaceAllStringFunc(line, func(m string) string {
				sub := uriAttrRe.FindStringSubmatch(m)
				if sub == nil {
					return m
				}
				return "URI=\"" + proxied(sub[1]) + "\""
			}))
		} else {
			out = append(out, proxied(stripped))
		}
	}
	return strings.Join(out, "\n") + "\n"
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// FetchPlaylist fetches one HLS playlist and rewrites every reference
// through the proxy (mirror of fetch_playlist, stream.py:749-829).
// TLS transport failures are retried a bounded number of times with
// cancellable backoff. Collision statuses (403/429/5xx) and WAF/challenge
// bodies get bounded, Retry-After-aware jittered retries and surface an
// UpstreamError so the handler can refresh the stream URL. Other failures
// return immediately. The returned error is generic for repeated TLS
// failures - raw TLS detail never reaches the browser - matching Python.
func (f *Fetcher) FetchPlaylist(ctx context.Context, url, username string, q int) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	failures := 0
	statusAttempts := 0
	statusRetries := 0
	statusBudget := 0
	for {
		if isStopped(ctx, nil) {
			return "", errCancelled
		}
		attemptCtx, cancel := context.WithTimeout(ctx, playlistTimeout)
		stopWatcher := startStopWatcher(ctx, cancel, nil)
		resp, finalURL, err := f.safeGet(attemptCtx, url, false, f.requestHeaders(url))
		if err == nil {
			if resp.StatusCode >= 400 {
				collectBodyForProbe(resp.Header, resp.Body)
				err = upstreamErrorFor(resp.StatusCode, resp.Header, url, 0)
				resp = nil
			} else {
				body, rerr := io.ReadAll(resp.Body)
				ct := resp.Header.Get("Content-Type")
				ra, _ := parseRetryAfter(resp.Header, time.Now())
				resp.Body.Close()
				stopWatcher()
				cancel()
				if rerr != nil {
					if isStopped(ctx, nil) {
						return "", errCancelled
					}
					return "", rerr
				}
				if isChallengeBody(ct, body) {
					err = &UpstreamError{StatusCode: 200, RetryAfter: ra, Retryable: true}
				} else {
					// Relative references resolve against the final
					// retrieval URI after redirects (stream.py:802-804).
					return rewritePlaylist(string(body), finalURL, username, q), nil
				}
			}
		}
		if resp != nil {
			resp.Body.Close()
		}
		stopWatcher()
		cancel()
		if isStopped(ctx, nil) {
			return "", errCancelled
		}
		var uerr *UpstreamError
		if errors.As(err, &uerr) {
			if statusAttempts == 0 {
				statusBudget = statusRetryBudget(uerr.StatusCode, uerr.RetryAfter)
			}
			statusAttempts++
			uerr.Attempts = statusAttempts
			if statusRetries < statusBudget {
				statusRetries++
				if !waitForRetry(ctx, nil, statusBackoff(uerr.StatusCode, uerr.RetryAfter, statusRetries)) {
					return "", errCancelled
				}
				continue
			}
			return "", uerr
		}
		if !isTLSError(err) {
			return "", err
		}
		f.invalidateSessions()
		failures++
		if failures >= defaultMaxFailures {
			return "", errors.New("stream: playlist unavailable after repeated TLS failures")
		}
		if !waitForRetry(ctx, nil, jitterDelay(cappedBackoff(playlistRetryDelay, failures))) {
			return "", errCancelled
		}
	}
}

// PipeAsset proxies one HLS asset (segment/key/init) to write, mirroring
// pipe_asset (stream.py:832-914):
//
//   - the target must pass Allowed (re-validated on every redirect hop);
//   - TLS failures while connecting are retried with bounded backoff;
//   - a TLS/transport drop after bytes were written ends the response
//     cleanly (nil error) and discards the sessions, so hls.js
//     re-requests the fragment instead of receiving duplicated bytes;
//   - any write error means the browser hung up and is returned.
//
// Unlike Python (which swallows upstream failures silently), Go returns
// the connect-phase error - a disallowed URL, an HTTP status such as 404,
// or the last transport error after retries - so the handler can log it
// and answer 502 instead of an empty 200.
func (f *Fetcher) PipeAsset(ctx context.Context, target string, write func([]byte) error, shouldStop func() bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if write == nil {
		return errors.New("stream: nil write callback")
	}
	if !allowedChecker(target) {
		return errDisallowedURL
	}
	if isStopped(ctx, shouldStop) {
		return nil
	}

	failures := 0
	statusAttempts := 0
	statusRetries := 0
	statusBudget := 0
	var resp *http.Response
	var cancel context.CancelFunc
	var stopWatcher func()
	for {
		if isStopped(ctx, shouldStop) {
			return nil
		}
		var attemptCtx context.Context
		attemptCtx, cancel = context.WithCancel(ctx)
		stopWatcher = startStopWatcher(ctx, cancel, shouldStop)
		r, _, err := f.safeGet(attemptCtx, target, true, f.requestHeaders(target))
		if err == nil {
			if r.StatusCode >= 400 {
				collectBodyForProbe(r.Header, r.Body)
				err = upstreamErrorFor(r.StatusCode, r.Header, target, 0)
				r = nil
			} else {
				resp = r
				break
			}
		}
		if r != nil {
			r.Body.Close()
		}
		stopWatcher()
		cancel()
		if isStopped(ctx, shouldStop) {
			return nil
		}
		var uerr *UpstreamError
		if errors.As(err, &uerr) {
			if statusAttempts == 0 {
				statusBudget = statusRetryBudget(uerr.StatusCode, uerr.RetryAfter)
			}
			statusAttempts++
			uerr.Attempts = statusAttempts
			if statusRetries < statusBudget {
				statusRetries++
				if !waitForRetry(ctx, shouldStop, statusBackoff(uerr.StatusCode, uerr.RetryAfter, statusRetries)) {
					return nil
				}
				continue
			}
			return uerr
		}
		if !isTLSError(err) {
			return err
		}
		f.invalidateSessions()
		failures++
		if failures >= defaultMaxFailures {
			return err
		}
		if !waitForRetry(ctx, shouldStop, jitterDelay(retryDelayFor(failures))) {
			return nil
		}
	}

	// HLS segments are normally binary, but a WAF/captcha challenge can come
	// back as HTTP 200 text/html. Buffer the first small prefix until it is
	// clearly media (or an EOF-delimited key/init file) so a challenge page is
	// never forwarded to hls.js as if it were a segment, and surface a typed
	// UpstreamError so the handler records the cooldown/refresh signal.
	probe := &challengeProbe{contentType: resp.Header.Get("Content-Type")}
	challengeErr := func() *UpstreamError {
		ra, _ := parseRetryAfter(resp.Header, time.Now())
		return &UpstreamError{StatusCode: 200, RetryAfter: ra, Retryable: true, Attempts: 1, URL: target}
	}
	closeAttempt := func() {
		resp.Body.Close()
		if stopWatcher != nil {
			stopWatcher()
		}
		if cancel != nil {
			cancel()
		}
	}
	upstreamDropped := false
	shouldStopMid := false
	buf := make([]byte, assetChunkSize)
	for {
		if isStopped(ctx, shouldStop) {
			shouldStopMid = true
			break
		}
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			toWrite, isChallenge := probe.feed(buf[:n])
			if isChallenge {
				closeAttempt()
				return challengeErr()
			}
			// Outside every upstream try block: write failures propagate.
			if len(toWrite) > 0 {
				if werr := write(toWrite); werr != nil {
					closeAttempt()
					return werr
				}
			}
		}
		if rerr == io.EOF {
			tail, isChallenge := probe.finish()
			if isChallenge {
				closeAttempt()
				return challengeErr()
			}
			if len(tail) > 0 {
				if werr := write(tail); werr != nil {
					closeAttempt()
					return werr
				}
			}
			break
		}
		if rerr != nil {
			// Flush any prefix held by the challenge probe before treating
			// this as a mid-stream drop; small bodies with no Content-Type
			// must maintain the old "deliver prefix, swallow drop" behavior.
			tail, isChallenge := probe.finish()
			if isChallenge {
				closeAttempt()
				return challengeErr()
			}
			if len(tail) > 0 {
				if werr := write(tail); werr != nil {
					closeAttempt()
					return werr
				}
			}
			if isStopped(ctx, shouldStop) {
				shouldStopMid = true
			} else {
				upstreamDropped = true
			}
			break
		}
	}
	resp.Body.Close()
	if stopWatcher != nil {
		stopWatcher()
	}
	if cancel != nil {
		cancel()
	}
	if shouldStopMid {
		return nil
	}
	if upstreamDropped {
		f.invalidateSessions()
	}
	return nil
}
