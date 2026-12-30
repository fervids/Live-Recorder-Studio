package tiktok

import (
	"context"
	"errors"
	"net/url"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
)

// WarmForYou lands one navigation like a browser first visit (best-effort,
// mirrors _PacedLiveInfoFetcher._create_api warming).
func (a *API) WarmForYou(ctx context.Context) {
	_, _ = a.getBrowser(ctx, BaseURL+"/foryou", fingerprint.KindNav, "", nil, true, false)
}

// accountInfoURL answers "session_expired" for a dead login. Ordinary pages
// such as /foryou load for signed-out visitors, so they prove nothing.
var accountInfoURL = BaseURL + "/passport/web/account/info/"

// ProbeCookies asks TikTok whether the current cookies are still signed in.
// Only TikTok's explicit answer counts as "ok" or "expired"; a refused request
// is "blocked" and anything else is "unknown".
func (a *API) ProbeCookies(ctx context.Context) (string, error) {
	if !a.hasCookies() {
		return "expired", errors.New("no cookies configured")
	}
	resp, err := a.getBrowser(ctx, accountInfoURL, fingerprint.KindXHR, BaseURL+"/", url.Values{"aid": {"1459"}}, true, true)
	if err != nil {
		var rl *RateLimitedError
		if errors.As(err, &rl) {
			return "blocked", nil
		}
		return "unknown", err
	}
	payload, err := resp.JSONMap()
	if err != nil {
		return "unknown", nil
	}
	if payload["message"] == "success" {
		return "ok", nil
	}
	if asString(asMap(payload["data"])["name"]) == "session_expired" {
		return "expired", nil
	}
	return "unknown", nil
}
