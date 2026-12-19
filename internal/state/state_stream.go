package state

import (
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/platform"
	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// PreviewAccount returns the account's current streams for preview routing
// (mirror of the acc["streams"] reads in server._preview/_stream/_hls).
func (s *State) PreviewAccount(name string) (streams []tiktok.Stream, username string, cookieIdx *int64, found bool) {
	key := strings.ToLower(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[key]
	if !ok {
		return nil, "", nil, false
	}
	streams = append([]tiktok.Stream(nil), acc.Streams...)
	if acc.CookieProfile != nil {
		v := *acc.CookieProfile
		cookieIdx = &v
	}
	return streams, acc.Username, cookieIdx, true
}

// StreamFetcherFor returns the cached media Fetcher for a cookie profile
// (mirror of stream._session keyed by cookies/device/proxy).
func (s *State) StreamFetcherFor(cookieIdx *int64) *stream.Fetcher {
	cookies, deviceID := s.cookieProfile(cookieIdx)
	return stream.NewFetcher(cookies, deviceID, s.SettingString("proxy"), s.buildProfile())
}

// StreamFetcherForAccount is the provider-aware variant used by preview
// handlers. It carries the account's provider Referer so media requests to
// non-TikTok CDNs do not inherit TikTok's default Referer.
func (s *State) StreamFetcherForAccount(name string) *stream.Fetcher {
	key := strings.ToLower(name)
	s.mu.Lock()
	acc, ok := s.accounts[key]
	var cookieIdx *int64
	platformID := "tiktok"
	if ok {
		if acc.CookieProfile != nil {
			v := *acc.CookieProfile
			cookieIdx = &v
		}
		if acc.Platform != "" {
			platformID = acc.Platform
		}
	}
	s.mu.Unlock()

	referer := ""
	if p := platform.Get(platformID); p != nil && p.ID() != "tiktok" {
		referer = p.Referer()
	}
	return s.StreamFetcherForReferer(referer, cookieIdx)
}

// StreamFetcherForReferer builds (or reuses) a media Fetcher with an explicit
// Referer override, used by transient previews that have no stored account.
func (s *State) StreamFetcherForReferer(referer string, cookieIdx *int64) *stream.Fetcher {
	cookies, deviceID := s.cookieProfile(cookieIdx)
	return stream.NewFetcherWithReferer(cookies, deviceID, s.SettingString("proxy"), s.buildProfile(), referer)
}

// NotePreview is implemented in state_discord.go.

// SetStreamsForTest sets an account's streams (test seam for handler tests).
func (s *State) SetStreamsForTest(username string, streams []tiktok.Stream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if acc, ok := s.accounts[strings.ToLower(username)]; ok {
		acc.Streams = streams
		acc.Live = len(streams) > 0
	}
}
