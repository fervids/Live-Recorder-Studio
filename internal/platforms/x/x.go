// Package xplatform implements platform.Provider for X (Twitter) live video
// broadcasts. Public REST endpoints return an HLS playback URL without any
// cookies or authentication, so this provider deliberately stays stateless.
package xplatform

import (
	"context"
	"regexp"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// XProvider is the X.com broadcast provider.
type XProvider struct{}

func (XProvider) ID() string          { return "x" }
func (XProvider) DisplayName() string { return "X (Twitter)" }
func (XProvider) Referer() string     { return "https://x.com/" }

var (
	// Broadcast IDs observed from X are 12-15 chars, usually starting with
	// 1 or 2. Accept any 8-32 char token after /i/broadcasts/ so the URL
	// form stays forward compatible, but keep bare IDs strict; otherwise
	// an ordinary TikTok handle would be claimed by X.
	xBroadcastURLRe = regexp.MustCompile(`(?i)^(?:https?://)?(?:www\.|mobile\.)?(?:x|twitter)\.com/i/broadcasts/([A-Za-z0-9_-]{8,32})/?(?:[?#].*)?$`)
	xBareIDRe       = regexp.MustCompile(`^[12][A-Za-z0-9]{10,20}$`)
	xKeyPrefixRe    = regexp.MustCompile(`(?i)^x_`)
)

// BroadcastIDFromInput recognises an X broadcast URL, a bare broadcast ID,
// or an already-prefixed account key. It returns the raw broadcast ID.
func BroadcastIDFromInput(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", false
	}
	if m := xBroadcastURLRe.FindStringSubmatch(v); m != nil {
		return m[1], true
	}
	if xBareIDRe.MatchString(v) {
		return v, true
	}
	if stripped := xKeyPrefixRe.ReplaceAllString(v, ""); xBareIDRe.MatchString(stripped) {
		return stripped, true
	}
	return "", false
}

func (XProvider) ParseInput(raw string) (string, string, bool) {
	id, ok := BroadcastIDFromInput(raw)
	if !ok {
		return "", "", false
	}
	liveURL := ""
	if m := xBroadcastURLRe.FindStringSubmatch(strings.TrimSpace(raw)); m != nil {
		liveURL = strings.TrimSpace(raw)
		if !strings.HasPrefix(strings.ToLower(liveURL), "http") {
			liveURL = "https://" + liveURL
		}
	}
	// Prefixing the account key prevents collisions with other platforms
	// and makes platform identity visible in account lists and file paths.
	return "x_" + id, liveURL, true
}

func broadcastID(roomID, username, liveURL string) string {
	for _, candidate := range []string{roomID, username, liveURL} {
		if id, ok := BroadcastIDFromInput(candidate); ok {
			return id
		}
	}
	return ""
}

func (XProvider) Resolve(rc platform.ResolveContext, username, liveURL, roomID string) (liveinfo.Info, error) {
	ctx := rc.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := rc.TimeoutS
	if timeout <= 0 {
		timeout = 20
	}

	id := broadcastID(roomID, username, liveURL)
	info := liveinfo.Info{RoomID: id, Username: "x_" + id}
	if id == "" {
		info.IsUnknown = true
		info.Error = "could not resolve X broadcast ID"
		return info, nil
	}

	res, err := FetchBroadcast(ctx, id, rc.Proxy, timeout)
	if err != nil {
		info.IsUnknown = true
		info.Error = err.Error()
		return info, nil
	}

	switch strings.ToUpper(res.State) {
	case "RUNNING", "LIVE":
		info.IsLive = true
	case "NOT_STARTED", "ENDED":
		info.IsLive = false
	default:
		// Unknown state: trust an explicit live playback status, but keep
		// replay-only URLs from being presented as live.
		info.IsLive = strings.EqualFold(res.StreamStatus, "LIVE_PUBLIC") &&
			!strings.Contains(strings.ToLower(res.PlaybackURL), "type=replay")
	}

	info.RoomID = res.ID
	info.Username = "x_" + res.ID
	info.Title = "X broadcast " + res.ID
	info.Nickname = "X broadcast " + res.ID
	info.Viewers = res.Viewers
	info.CoverURL = res.ImageURL
	info.AvatarURL = res.ImageURL
	info.RawStatus = res.State + "/" + res.StreamStatus
	if res.PlaybackURL != "" {
		stream := tiktok.Stream{Label: "auto", URL: res.PlaybackURL, Format: "hls"}
		info.Streams = []tiktok.Stream{stream}
		info.LiveURLs = []string{res.PlaybackURL}
		info.LiveURL = res.PlaybackURL
	}
	return info, nil
}

func (XProvider) Warm(platform.ResolveContext) {}

func (XProvider) CheckCookies(platform.ResolveContext) (string, error) { return "ok", nil }

func init() {
	platform.Register(XProvider{})
}
