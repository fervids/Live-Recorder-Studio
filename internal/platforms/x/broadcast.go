package xplatform

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// apiBase is a package variable so tests can point it at an httptest server.
var apiBase = "https://api.x.com/1.1"

// BroadcastResult is the provider-neutral resolution of one X broadcast.
type BroadcastResult struct {
	ID                 string
	MediaKey           string
	State              string
	ImageURL           string
	Viewers            int64
	AvailableForReplay bool
	TwitterUserID      string
	TweetID            string
	PlaybackURL        string
	StreamStatus       string
	StreamType         string
}

type broadcastPayload struct {
	Broadcasts map[string]broadcastEntry `json:"broadcasts"`
}

type broadcastEntry struct {
	ID                 string `json:"id"`
	MediaKey           string `json:"media_key"`
	State              string `json:"state"`
	ImageURL           string `json:"image_url"`
	TotalWatching      string `json:"total_watching"`
	AvailableForReplay bool   `json:"available_for_replay"`
	TwitterUserID      string `json:"twitter_user_id"`
	TweetID            string `json:"tweet_id"`
}

type statusPayload struct {
	Source struct {
		Location   string `json:"location"`
		Playback   string `json:"noRedirectPlaybackUrl"`
		Status     string `json:"status"`
		StreamType string `json:"streamType"`
	} `json:"source"`
}

func newClient(proxy string, timeout time.Duration) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		if parsed, err := url.Parse(proxy); err == nil {
			transport.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

func getJSON(ctx context.Context, client *http.Client, rawURL string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("x api HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("x api invalid JSON: %v", err)
	}
	return nil
}

func validPlaybackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil {
		return false
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	return host == "video.pscp.tv" || strings.HasSuffix(host, ".video.pscp.tv")
}

func parseViewers(raw string) int64 {
	clean := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	v, err := strconv.ParseInt(clean, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// FetchBroadcast resolves an X broadcast ID into liveness + HLS playback.
// It uses only the public, unauthenticated REST endpoints.
func FetchBroadcast(ctx context.Context, id, proxy string, timeoutS float64) (BroadcastResult, error) {
	result := BroadcastResult{ID: id}
	if ctx == nil {
		ctx = context.Background()
	}
	if timeoutS <= 0 {
		timeoutS = 20
	}
	client := newClient(proxy, time.Duration(timeoutS*float64(time.Second)))

	var payload broadcastPayload
	showURL := apiBase + "/broadcasts/show.json?ids=" + url.QueryEscape(id) + "&include_events=true"
	if err := getJSON(ctx, client, showURL, &payload); err != nil {
		return result, err
	}

	entry, ok := payload.Broadcasts[id]
	if !ok {
		// Some X responses key the map by broadcast_id rather than id.
		for _, candidate := range payload.Broadcasts {
			if candidate.ID == id {
				entry = candidate
				ok = true
				break
			}
		}
	}
	if !ok {
		return result, fmt.Errorf("x broadcast %s not found", id)
	}

	result.MediaKey = entry.MediaKey
	result.State = entry.State
	result.ImageURL = entry.ImageURL
	result.Viewers = parseViewers(entry.TotalWatching)
	result.AvailableForReplay = entry.AvailableForReplay
	result.TwitterUserID = entry.TwitterUserID
	result.TweetID = entry.TweetID
	if result.MediaKey == "" {
		return result, fmt.Errorf("x broadcast %s has no media key", id)
	}

	var status statusPayload
	statusURL := apiBase + "/live_video_stream/status/" + url.PathEscape(result.MediaKey)
	if err := getJSON(ctx, client, statusURL, &status); err != nil {
		return result, err
	}
	result.StreamStatus = status.Source.Status
	result.StreamType = status.Source.StreamType
	playback := strings.TrimSpace(status.Source.Playback)
	if playback == "" {
		playback = strings.TrimSpace(status.Source.Location)
	}
	if playback != "" {
		if !validPlaybackURL(playback) {
			return result, fmt.Errorf("x broadcast %s returned an untrusted playback host", id)
		}
		result.PlaybackURL = playback
	}
	return result, nil
}
