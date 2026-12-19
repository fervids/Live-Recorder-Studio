package kickplatform

import (
	"context"
	"errors"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// RecorderAPI adapts a tiktok.API (used for the generic HLS download path) to
// Kick by overriding room/stream resolution.
type RecorderAPI struct {
	*tiktok.API
	Slug string
}

func NewRecorderAPI(api *tiktok.API, slug string) *RecorderAPI {
	return &RecorderAPI{API: api, Slug: slug}
}

func (k *RecorderAPI) GetRoomAndUserFromURL(ctx context.Context, rawURL string) (string, string, error) {
	return "", "", errors.New("kick: url resolution not supported")
}

func (k *RecorderAPI) GetUserFromRoomID(ctx context.Context, roomID string) (string, error) {
	return k.Slug, nil
}

func (k *RecorderAPI) GetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	return user, nil
}

func (k *RecorderAPI) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	info, err := FetchChannel(ctx, k.Slug, "")
	if err != nil {
		return false, nil, nil, err
	}
	if !info.IsLive {
		return false, nil, nil, nil
	}
	return true, nil, info.Streams, nil
}

// Ensure interface compliance.
var _ recorder.API = (*RecorderAPI)(nil)
