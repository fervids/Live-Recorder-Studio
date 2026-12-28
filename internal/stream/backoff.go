package stream

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Collision-tolerant upstream failure handling for long-lived previews.
// Signed CDN URLs expire and TikTok can answer 403/410/429/503 or a WAF
// challenge mid-session. Retrying those on the old 100-200ms FLV reconnect
// cadence hammers the CDN when dozens of tiles reconnect together, so status
// failures use a bounded retry budget with Retry-After and jittered backoff,
// and surface an UpstreamError that the server can use to refresh the URL.

const (
	maxRetryAfter      = 45 * time.Second // never hold a browser pipe open indefinitely
	defaultStatusDelay = 2 * time.Second
	jitterSpread       = 0.25 // +/-25% to break synchronized reconnect storms
	minRetryDelay      = 10 * time.Millisecond
	challengeProbeSize = 1024 // bytes inspected before emitting a response body
)

// jitterFn is a seam for deterministic tests; production uses random jitter.
var jitterFn = func(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	spread := float64(base) * jitterSpread
	offset := (rand.Float64()*2 - 1) * spread
	out := time.Duration(float64(base) + offset)
	if out < minRetryDelay {
		out = minRetryDelay
	}
	return out
}

// jitterDelay applies symmetric jitter to an existing reconnect backoff so
// that 36 tiles recovering together do not hit the CDN in lockstep.
func jitterDelay(base time.Duration) time.Duration {
	return jitterFn(base)
}

// UpstreamError describes a non-success CDN response (or a 200 WAF/challenge
// body) that a preview proxy could not serve. StatusCode is the HTTP status
// (200 for a challenge body). RetryAfter is the capped Retry-After value from
// the response, when present. Retryable reports whether a refreshed stream URL
// may recover the preview (403/429/5xx/WAF), as opposed to a dead stream
// (404/410). Attempts counts the upstream requests made for this episode.
// It never carries upstream body or header values to the browser.
type UpstreamError struct {
	StatusCode int
	RetryAfter time.Duration
	Retryable  bool
	Attempts   int
	URL        string // for errors.As compatibility only; never in Error()
}

func (e *UpstreamError) Error() string {
	msg := fmt.Sprintf("stream: upstream HTTP %d after %d attempt(s)", e.StatusCode, e.Attempts)
	if e.RetryAfter > 0 {
		msg += fmt.Sprintf(" (retry-after %s)", e.RetryAfter.Round(time.Millisecond))
	}
	return msg
}

// Unwrap keeps legacy callers that assert *tiktok.HTTPStatusError working.
func (e *UpstreamError) Unwrap() error {
	return &tiktok.HTTPStatusError{Code: e.StatusCode, URL: e.URL}
}

// parseRetryAfter accepts delta-seconds and HTTP-date Retry-After headers,
// capped at maxRetryAfter. Negative or unparseable values yield (0, false).
func parseRetryAfter(h http.Header, now time.Time) (time.Duration, bool) {
	if h == nil {
		return 0, false
	}
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}
	var d time.Duration
	if secs, err := strconv.ParseFloat(raw, 64); err == nil {
		if secs > 0 {
			d = time.Duration(secs * float64(time.Second))
		}
	} else if when, err := http.ParseTime(raw); err == nil {
		if delta := when.Sub(now); delta > 0 {
			d = delta
		}
	}
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d, d > 0
}

// statusRetryBudget is the number of *additional* attempts allowed for one
// status failure episode. 404/410 mean the signed URL is dead: fail fast so
// the server can refresh it instead of hammering the CDN.
func statusRetryBudget(status int, retryAfter time.Duration) int {
	switch {
	case status == 429:
		// Respect a long Retry-After with a single follow-up probe.
		if retryAfter >= 2*time.Second {
			return 1
		}
		return 2
	case status == 403, status == 200: // 403 or WAF/challenge body
		return 1
	case status >= 500:
		return 1
	default:
		return 0
	}
}

// statusBackoff returns the jittered wait before the next attempt. Retry-After
// wins when present; otherwise the floor depends on the status class.
func statusBackoff(status int, retryAfter time.Duration, attempt int) time.Duration {
	base := defaultStatusDelay
	if retryAfter > 0 {
		base = retryAfter
	} else {
		switch {
		case status == 429:
			base = 3 * time.Second << min(attempt, 3)
		case status == 403 || status == 200:
			base = 2 * time.Second << min(attempt, 2)
		case status >= 500:
			base = 1 * time.Second << min(attempt, 2)
		}
	}
	if base > maxRetryAfter {
		base = maxRetryAfter
	}
	return jitterFn(base)
}

// upstreamErrorFor builds the typed error for an HTTP status response.
func upstreamErrorFor(status int, h http.Header, rawURL string, attempts int) *UpstreamError {
	ra, _ := parseRetryAfter(h, time.Now())
	return &UpstreamError{
		StatusCode: status,
		RetryAfter: ra,
		Retryable:  retryableStatus(status),
		Attempts:   attempts,
		URL:        rawURL,
	}
}

func retryableStatus(status int) bool {
	return status == 403 || status == 429 || status >= 500
}

var challengeMarkers = []string{
	"<!doctype html", "<html", "captcha", "challenge", "access denied",
	"verify you are human", "cf-mitigated", "request blocked", "incapsula",
	"akamai", "security check", "waf",
}

// isChallengeBody reports whether a 200 response body is an HTML/WAF challenge
// rather than FLV or HLS media. Only text-like bodies are inspected so the
// binary passthrough path cannot be tripped by accidental marker bytes.
func isChallengeBody(contentType string, data []byte) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return true
	}
	if ct != "" && !strings.Contains(ct, "text/") && !strings.Contains(ct, "json") {
		return false
	}
	if len(data) == 0 || !isTextLike(data) {
		return false
	}
	low := strings.ToLower(string(data))
	for _, marker := range challengeMarkers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func isTextLike(data []byte) bool {
	limit := len(data)
	if limit > challengeProbeSize {
		limit = challengeProbeSize
	}
	printable := 0
	for _, b := range data[:limit] {
		if b == '\t' || b == '\n' || b == '\r' || (b >= 0x20 && b <= 0x7e) {
			printable++
		}
	}
	return printable*10 >= limit*9
}

// challengeProbe buffers a small prefix of a response body until it can tell
// whether the response is a WAF/challenge page. Media bytes are emitted
// verbatim; passthrough (non-FLV) bodies are never modified.
type challengeProbe struct {
	contentType string
	buf         []byte
	decided     bool
	challenge   bool
}

func (p *challengeProbe) feed(data []byte) (emit []byte, challenge bool) {
	if p.decided {
		return data, false
	}
	p.buf = append(p.buf, data...)
	// Decide as soon as the prefix rules out a challenge so live media bytes
	// (or short passthrough chunks) are never buffered until EOF.
	ct := strings.ToLower(p.contentType)
	if strings.Contains(ct, "text/html") || strings.Contains(ct, "application/xhtml") {
		return p.decide()
	}
	if isChallengeBody(ct, p.buf) {
		return p.decide()
	}
	if len(p.buf) >= 3 && string(p.buf[:3]) == "FLV" {
		return p.decide()
	}
	if !isTextLike(p.buf) || strings.Contains(ct, "video/") || strings.Contains(ct, "audio/") {
		return p.decide()
	}
	if ct != "" && !strings.Contains(ct, "html") && !strings.Contains(ct, "json") {
		// Explicit non-HTML text/media types (text/plain, octet-stream,
		// MPEG-TS, keys, ...) are streamed as soon as no challenge marker
		// matched; buffering until 64 bytes would stall short segments and
		// key files whose upstream keeps the connection open.
		return p.decide()
	}
	if len(p.buf) >= 64 || len(p.buf) >= challengeProbeSize {
		return p.decide()
	}
	return nil, false
}

func (p *challengeProbe) finish() (emit []byte, challenge bool) {
	return p.decide()
}

func (p *challengeProbe) decide() ([]byte, bool) {
	if p.decided {
		return nil, p.challenge
	}
	p.decided = true
	p.challenge = isChallengeBody(p.contentType, p.buf)
	out := p.buf
	p.buf = nil
	if p.challenge {
		return nil, true
	}
	return out, false
}

// collectBodyForProbe drains a small prefix of a response body so the
// underlying connection can be reused, and detects challenge content.
func collectBodyForProbe(h http.Header, body io.Reader) []byte {
	if body == nil {
		return nil
	}
	if closer, ok := body.(io.Closer); ok {
		defer closer.Close()
	}
	data, _ := io.ReadAll(io.LimitReader(body, challengeProbeSize))
	return data
}
