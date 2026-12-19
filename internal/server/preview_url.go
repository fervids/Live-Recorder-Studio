package server

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	xplatform "github.com/fervids/Live-Recorder-Studio/internal/platforms/x"
	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// transientPreview lets "Preview without adding" use the same local HLS
// proxy as a tracked account, avoiding browser CORS and Referer problems
// from playing a CDN playlist directly. Entries are random, short lived and
// never persisted.
type transientPreview struct {
	streams  []tiktok.Stream
	username string
	expires  time.Time
}

var (
	transientMu       sync.Mutex
	transientPreviews = map[string]transientPreview{}
)

const transientPreviewTTL = 15 * time.Minute

func registerTransientPreview(rawURL string) (string, bool) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || !stream.Allowed(rawURL) {
		return "", false
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", false
	}
	token := hex.EncodeToString(buf)
	transientMu.Lock()
	defer transientMu.Unlock()
	// Bound memory if many previews are opened in one session.
	if len(transientPreviews) > 32 {
		for k, v := range transientPreviews {
			if time.Now().After(v.expires) {
				delete(transientPreviews, k)
			}
		}
	}
	transientPreviews[token] = transientPreview{
		streams:  []tiktok.Stream{{Label: "auto", URL: rawURL, Format: "hls"}},
		username: "preview_" + token[:8],
		expires:  time.Now().Add(transientPreviewTTL),
	}
	return token, true
}

// previewStreamsFor returns the streams for an account or a transient token.
// The fourth result reports whether this is a transient preview, so callers
// can choose the matching Referer-aware fetcher.
func (s *Server) previewStreamsFor(name string) ([]tiktok.Stream, string, bool, bool) {
	if entry, ok := lookupTransientPreview(name); ok {
		return entry.streams, entry.username, true, true
	}
	streams, username, _, found := s.State.PreviewAccount(name)
	return streams, username, found, false
}

// previewFetcherFor returns a fetcher with the right Referer for either a
// transient X preview or a normal tracked account.
func (s *Server) previewFetcherFor(name string, transient bool) *stream.Fetcher {
	if transient {
		return s.State.StreamFetcherForReferer(xplatform.XProvider{}.Referer(), nil)
	}
	return s.State.StreamFetcherForAccount(name)
}

func lookupTransientPreview(name string) (transientPreview, bool) {
	transientMu.Lock()
	defer transientMu.Unlock()
	entry, ok := transientPreviews[name]
	if !ok {
		return transientPreview{}, false
	}
	if time.Now().After(entry.expires) {
		delete(transientPreviews, name)
		return transientPreview{}, false
	}
	return entry, true
}
