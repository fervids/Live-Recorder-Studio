package tiktok

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
)

// WarmForYou lands one navigation like a browser first visit (best-effort,
// mirrors _PacedLiveInfoFetcher._create_api warming).
func (a *API) WarmForYou(ctx context.Context) {
	_, _ = a.getBrowser(ctx, BaseURL+"/foryou", fingerprint.KindNav, "", nil, true, false)
}

// ProbeCookies performs one paced navigation with the current cookie profile
// and returns a cookie-health verdict. A redirect to a login/passport path or
// a 401/403 means the session is no longer usable; 429 means rate-limited.
// Errors are returned separately so callers can keep the last known verdict.
func (a *API) ProbeCookies(ctx context.Context) (string, error) {
	if !a.hasCookies() {
		return "expired", errors.New("no cookies configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Bound the probe so a stalled TikTok response cannot hang the request.
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration((a.connectS+a.readS)*float64(time.Second)))
		defer cancel()
	}
	rawURL := BaseURL + "/foryou"
	if !a.waitForGap("api") {
		return "blocked", nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "unknown", err
	}
	for k, v := range a.client.HeadersFor(fingerprint.KindNav, rawURL, "") {
		req.Header.Set(k, v)
	}
	a.client.ApplyCookies(req)
	client := a.newBrowserClient(true) // follow redirects to see the final URL
	started := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(started).Seconds()
	if err != nil {
		if httpclient.IsTransientTransportError(err) {
			a.RefreshSessions()
		}
		return "unknown", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, challengeInspectLimit))
	finalURL := ""
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = strings.ToLower(resp.Request.URL.String())
	}
	gate := strings.Contains(finalURL, "/login") || strings.Contains(finalURL, "passport")
	a.observeResponse(fingerprint.KindNav, resp.StatusCode, latency, resp.Header, body,
		isChallengeResponse(resp.StatusCode, fingerprint.KindNav, body))
	if gate {
		return "expired", nil
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "expired", nil
	case http.StatusTooManyRequests:
		return "blocked", nil
	}
	return "ok", nil
}
