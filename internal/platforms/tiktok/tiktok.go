package tiktokplatform

import (
	"context"
	"net/url"
	"regexp"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// TikTokProvider is the reference platform implementation.
type TikTokProvider struct{}

func (TikTokProvider) ID() string          { return "tiktok" }
func (TikTokProvider) DisplayName() string { return "TikTok" }
func (TikTokProvider) Referer() string     { return "https://www.tiktok.com/" }

var (
	ttPlainUsernameRe = regexp.MustCompile(`^@?[A-Za-z0-9._]{1,40}$`)
	ttRoomIDRe        = regexp.MustCompile(`^[0-9]{1,25}$`)
	ttTikTokHostRe    = regexp.MustCompile(`(?i)^(?:www\.|vm\.|vt\.)?tiktok\.com$`)
	ttAtRe            = regexp.MustCompile(`(?i)(?:https?://)?(?:www\.|vm\.|vt\.)?tiktok\.com/@([^/?#\s]+)`)
	ttShortLinkRe     = regexp.MustCompile(`(?i)(?:https?://)?(?:vm|vt)\.tiktok\.com/[^\s]+`)
	ttHttpsPrefixRe   = regexp.MustCompile(`(?i)^https?://`)
	ttSplitFragment   = regexp.MustCompile(`[/?#\s]`)
)

// ParseRoomID returns the numeric room ID from a bare ID or a TikTok URL
// carrying a room_id query parameter, or "" when raw is not a room ID.
func ParseRoomID(raw string) string {
	v := strings.TrimSpace(raw)
	if ttRoomIDRe.MatchString(v) {
		return v
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !ttTikTokHostRe.MatchString(u.Hostname()) {
		return ""
	}
	id := strings.TrimSpace(u.Query().Get("room_id"))
	if ttRoomIDRe.MatchString(id) {
		return id
	}
	return ""
}

func (TikTokProvider) ParseInput(raw string) (string, string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", "", false
	}
	// Numeric tokens are room IDs, not usernames (handled by ParseRoomID).
	if ttRoomIDRe.MatchString(v) {
		return "", "", false
	}
	if ttPlainUsernameRe.MatchString(v) {
		return strings.TrimPrefix(v, "@"), "", true
	}
	if m := ttAtRe.FindStringSubmatch(v); m != nil {
		return strings.Trim(m[1], "/"), v, true
	}
	if ttShortLinkRe.MatchString(v) {
		u := v
		if !ttHttpsPrefixRe.MatchString(u) {
			u = "https://" + u
		}
		return "", u, true
	}
	if ParseRoomID(v) != "" {
		return "", "", false
	}
	// Fall back: treat as a bare token (mirrors state.ParseInput last branch).
	if !strings.ContainsAny(v, " ") {
		return ttSplitFragment.Split(strings.TrimPrefix(v, "@"), 2)[0], "", true
	}
	return "", "", false
}

func (TikTokProvider) Resolve(rc platform.ResolveContext, username, liveURL, roomID string) (liveinfo.Info, error) {
	ctx := rc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := rc.TimeoutS
	if timeout <= 0 {
		timeout = 30
	}
	api := tiktok.NewAPI(tiktok.Options{
		Proxy:           rc.Proxy,
		Cookies:         rc.Cookies,
		DeviceID:        rc.DeviceID,
		DefaultTimeoutS: timeout,
	})
	fetcher := &liveinfo.Fetcher{NewAPI: func() liveinfo.API { return api }}
	info := fetcher.Fetch(ctx, username, liveURL, roomID)
	// Fetcher owns the api lifecycle (it calls Close via defer inside Fetch).
	return info, nil
}

func (TikTokProvider) Warm(rc platform.ResolveContext) {
	ctx := rc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// Best-effort; ignore errors.
	api := tiktok.NewAPI(tiktok.Options{
		Proxy:    rc.Proxy,
		Cookies:  rc.Cookies,
		DeviceID: rc.DeviceID,
	})
	defer api.Close()
	api.WarmForYou(ctx)
}

func (TikTokProvider) CheckCookies(rc platform.ResolveContext) (string, error) {
	ctx := rc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	api := tiktok.NewAPI(tiktok.Options{
		Proxy:           rc.Proxy,
		Cookies:         rc.Cookies,
		DeviceID:        rc.DeviceID,
		DefaultTimeoutS: rc.TimeoutS,
	})
	defer api.Close()
	return api.ProbeCookies(ctx)
}

func init() {
	platform.Register(TikTokProvider{})
}
