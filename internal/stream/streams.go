package stream

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// StreamResolver is the slice of internal/tiktok.API that FetchStreams
// needs. *tiktok.API satisfies it. The resolver must be built with the
// same cookies/device/proxy identity as the Fetcher (Python's _api shared
// them, stream.py:526-536); FetchStreams only orchestrates resolution and
// parsing, so the Fetcher receiver carries no state into the calls.
type StreamResolver interface {
	ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error)
	GetRoomIDFromUser(ctx context.Context, user string) (string, error)
}

// liveURLLister is the optional fallback behind Python's
// get_live_url_candidates call (stream.py:590). *tiktok.API implements it
// via GetLiveURLs.
type liveURLLister interface {
	GetLiveURLs(ctx context.Context, roomID, user string) ([]string, error)
}

// FetchStreams resolves the best-first stream list for a username: room
// id lookup, then ResolveStream. Thin orchestration over StreamResolver -
// all parsing lives in internal/tiktok, exactly as Python's fetch_streams
// delegates to TikTokAPI.parse_room_streams (stream.py:583). There is no
// caching here, mirroring Python.
func (f *Fetcher) FetchStreams(ctx context.Context, api StreamResolver, username string) ([]tiktok.Stream, error) {
	if api == nil {
		return nil, errors.New("stream: nil stream resolver")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	roomID, err := api.GetRoomIDFromUser(ctx, username)
	if err != nil {
		return nil, err
	}
	if roomID == "" {
		return []tiktok.Stream{}, nil
	}
	return f.FetchStreamsForRoom(ctx, api, roomID, username)
}

// FetchStreamsForRoom mirrors fetch_streams for a known room id
// (stream.py:539-608): streams come from parsing the room/info payload
// (ResolveStream already parsed them); when that yields nothing, the
// candidate-URL list is the last resort, labelled "Stream N" best-first
// with levels -0, -1, ... If no streams are found at all, the resolver
// error (if any) is returned alongside the empty list so callers can log
// it; Python swallows it after the same fallback.
func (f *Fetcher) FetchStreamsForRoom(ctx context.Context, api StreamResolver, roomID, user string) ([]tiktok.Stream, error) {
	if api == nil {
		return nil, errors.New("stream: nil stream resolver")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_, payload, streams, resolveErr := api.ResolveStream(ctx, roomID, user)
	if len(streams) > 0 {
		return streams, nil
	}
	if payload != nil {
		if parsed := tiktok.ParseRoomStreams(payload); len(parsed) > 0 {
			return parsed, nil
		}
	}
	if lister, ok := api.(liveURLLister); ok {
		if urls, lerr := lister.GetLiveURLs(ctx, roomID, user); lerr == nil && len(urls) > 0 {
			out := make([]tiktok.Stream, 0, len(urls))
			for i, u := range urls {
				format := "flv"
				if strings.Contains(strings.ToLower(u), ".m3u8") {
					format = "hls"
				}
				out = append(out, tiktok.Stream{
					Label:  fmt.Sprintf("Stream %d", i+1),
					URL:    u,
					Format: format,
					Level:  -i,
				})
			}
			return out, nil
		}
	}
	return []tiktok.Stream{}, resolveErr
}
