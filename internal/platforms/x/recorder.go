package xplatform

import (
	"context"
	"fmt"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// RecorderAPI adapts the generic HLS download path to X broadcasts. The
// recorder.Job still builds an API client for stream resolution and reconnects
// even when capture itself is plain ffmpeg HLS, so X needs an implementation
// of recorder.API that resolves broadcasts instead of TikTok rooms.
// Embedding *tiktok.API satisfies the transport/session methods we do not use.
type RecorderAPI struct {
	*tiktok.API
	ID      string
	Proxy   string
	Timeout float64
}

func NewRecorderAPI(api *tiktok.API, id, proxy string, timeout float64) *RecorderAPI {
	return &RecorderAPI{API: api, ID: id, Proxy: proxy, Timeout: timeout}
}

func (r *RecorderAPI) broadcastID(roomID, user, rawURL string) string {
	for _, candidate := range []string{r.ID, roomID, user, rawURL} {
		if id, ok := BroadcastIDFromInput(candidate); ok {
			return id
		}
	}
	return ""
}

func (r *RecorderAPI) GetRoomAndUserFromURL(ctx context.Context, rawURL string) (string, string, error) {
	id, ok := BroadcastIDFromInput(rawURL)
	if !ok {
		return "", "", fmt.Errorf("x: not a broadcast URL")
	}
	return id, "x_" + id, nil
}

func (r *RecorderAPI) GetUserFromRoomID(ctx context.Context, roomID string) (string, error) {
	id, ok := BroadcastIDFromInput(roomID)
	if !ok {
		return "", fmt.Errorf("x: invalid broadcast ID %q", roomID)
	}
	return "x_" + id, nil
}

func (r *RecorderAPI) GetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	id, ok := BroadcastIDFromInput(user)
	if !ok {
		return "", fmt.Errorf("x: invalid broadcast account %q", user)
	}
	return id, nil
}

func (r *RecorderAPI) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	id := r.broadcastID(roomID, user, "")
	if id == "" {
		return false, nil, nil, fmt.Errorf("x: no broadcast ID to resolve")
	}
	res, err := FetchBroadcast(ctx, id, r.Proxy, r.Timeout)
	if err != nil {
		return false, nil, nil, err
	}
	live := res.State == "RUNNING" || res.State == "LIVE"
	if !live || res.PlaybackURL == "" {
		return false, nil, nil, nil
	}
	streams := []tiktok.Stream{{Label: "auto", URL: res.PlaybackURL, Format: "hls"}}
	return true, nil, streams, nil
}

var _ recorder.API = (*RecorderAPI)(nil)
