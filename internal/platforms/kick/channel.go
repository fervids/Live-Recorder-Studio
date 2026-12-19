// internal/platforms/kick/channel.go
package kickplatform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// FetchChannel resolves a Kick channel's liveness + stream URLs.
func FetchChannel(ctx context.Context, slug string, proxy string) (liveinfo.Info, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	info := liveinfo.Info{Username: slug, RoomID: slug}
	if slug == "" {
		return info, fmt.Errorf("empty slug")
	}
	apiURL := "https://kick.com/api/v2/channels/" + url.PathEscape(slug)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return info, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return info, err
	}
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("kick API HTTP %d", resp.StatusCode)
	}
	var ch kickChannel
	if err := json.Unmarshal(body, &ch); err != nil {
		return info, err
	}
	if ch.User.Username != "" {
		info.Username = ch.User.Username
		info.Nickname = ch.User.Username
	}
	info.AvatarURL = ch.User.ProfilePic

	ls := ch.Livestream
	if ls == nil || !ls.IsLive {
		info.IsLive = false
		return info, nil
	}
	info.IsLive = true
	if ls.SessionTitle != "" {
		info.Title = ls.SessionTitle
	} else if ls.Title != "" {
		info.Title = ls.Title
	}
	info.Viewers = ls.ViewerCount

	streamURL := ls.PlaybackURL
	if streamURL == "" {
		streamURL = ch.PlaybackURL
	}
	if streamURL != "" {
		info.LiveURLs = append(info.LiveURLs, streamURL)
		info.LiveURL = streamURL
		info.Streams = []tiktok.Stream{{Label: "auto", URL: streamURL, Format: "hls"}}
	}
	return info, nil
}

// keep kickChannel/kickUser/kickLivestream types here (moved from kick.go)
type kickUser struct {
	Username   string `json:"username"`
	ProfilePic string `json:"profile_pic"`
}

type kickLivestream struct {
	SessionTitle string `json:"session_title"`
	Title        string `json:"title"`
	IsLive       bool   `json:"is_live"`
	ViewerCount  int64  `json:"viewer_count"`
	PlaybackURL  string `json:"playback_url"`
}

type kickChannel struct {
	PlaybackURL string         `json:"playback_url"`
	User        kickUser       `json:"user"`
	Livestream  *kickLivestream `json:"livestream"`
}
