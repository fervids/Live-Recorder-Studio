package state

import (
	"strings"

	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// PreviewAccountState returns the account's current streams and the timestamp
// of its last live check (mirror of the acc["streams"] reads in
// server._preview/_stream/_hls). The extra timestamp lets preview handlers
// tell fresh cached URLs from stale ones without a second lock acquisition.
func (s *State) PreviewAccountState(name string) (streams []tiktok.Stream, username string, cookieIdx *int64, lastChecked int64, found bool) {
	key := strings.ToLower(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	acc, ok := s.accounts[key]
	if !ok {
		return nil, "", nil, 0, false
	}
	streams = append([]tiktok.Stream(nil), acc.Streams...)
	if acc.CookieProfile != nil {
		v := *acc.CookieProfile
		cookieIdx = &v
	}
	return streams, acc.Username, cookieIdx, acc.LastChecked, true
}

// PreviewAccount returns the account's current streams for preview routing
// (mirror of the acc["streams"] reads in server._preview/_stream/_hls).
func (s *State) PreviewAccount(name string) (streams []tiktok.Stream, username string, cookieIdx *int64, found bool) {
	streams, username, cookieIdx, _, found = s.PreviewAccountState(name)
	return streams, username, cookieIdx, found
}

// StreamFetcherFor returns the cached media Fetcher for a cookie profile
// (mirror of stream._session keyed by cookies/device/proxy).
func (s *State) StreamFetcherFor(cookieIdx *int64) *stream.Fetcher {
	cookies, deviceID := s.cookieProfile(cookieIdx)
	return stream.NewFetcher(cookies, deviceID, s.SettingString("proxy"), s.buildProfile())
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
