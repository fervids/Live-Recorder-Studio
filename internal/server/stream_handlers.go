package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/stream"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Phase 3 preview surface: /api/preview, /stream, /hls (mirror server.py
// _preview/_stream/_hls).

var urlTokenRe = regexp.MustCompile(`\b[A-Za-z][A-Za-z0-9+.-]*://[^\s<>"']+`)

// First preview bytes should arrive within a couple of seconds; a silent CDN
// connection otherwise leaves the tile on its fallback letter forever.
var previewFirstByteTimeout = 12 * time.Second

func scrubLogText(text string) string {
	return urlTokenRe.ReplaceAllString(httpclient.Redact(text), "<url>")
}

// scrubText mirrors Python _scrub_log_text: replace known secrets (the
// configured proxy and webhook URL, every cookie value and device_id)
// with <redacted>, then apply URL scrubbing. Callers must not hold
// s.State's mutex (settings snapshot taken here) or s.heavyMu.
func (s *Server) scrubText(text string) string {
	secrets := s.State.CookieSecrets()
	if snap := s.State.SettingsSnapshot(); snap != nil {
		for _, k := range []string{"proxy", "webhook_url", "euler_api_key"} {
			if v, ok := snap[k].(string); ok && v != "" {
				secrets = append(secrets, v)
			}
		}
	}
	seen := map[string]bool{}
	uniq := secrets[:0]
	for _, sec := range secrets {
		if sec != "" && !seen[sec] {
			seen[sec] = true
			uniq = append(uniq, sec)
		}
	}
	sort.Slice(uniq, func(i, j int) bool { return len(uniq[i]) > len(uniq[j]) })
	for _, sec := range uniq {
		text = strings.ReplaceAll(text, sec, "<redacted>")
	}
	return scrubLogText(text)
}

func parseQ(r *http.Request) int {
	raw := r.URL.Query().Get("q")
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return n
}

func clampIdx(idx, n int) int {
	if idx < 0 {
		return 0
	}
	if n > 0 && idx > n-1 {
		return n - 1
	}
	return idx
}

func (s *Server) applyOriginHeaders(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" {
		addVaryOrigin(w.Header())
		if s.originAllowed(r, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
	}
}

// chunkStart mirrors _chunk_start: headers commit immediately (200 chunked),
// then write() streams and flushes each chunk.
func (s *Server) chunkStart(w http.ResponseWriter, r *http.Request, ctype string) (func([]byte) error, http.Flusher) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Cache-Control", "no-store")
	s.applyOriginHeaders(w, r)
	flusher, _ := w.(http.Flusher)
	w.WriteHeader(200)
	if flusher != nil {
		flusher.Flush()
	}
	write := func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	return write, flusher
}

func setRetryAfter(w http.ResponseWriter, d time.Duration) {
	if d <= 0 {
		return
	}
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
}

// notePreviewFailure records an upstream CDN error and returns the cooldown
// other tiles should observe before reconnecting.
func (s *Server) notePreviewFailure(name string, err error) time.Duration {
	var ue *stream.UpstreamError
	if !errors.As(err, &ue) {
		return 0
	}
	return s.State.NotePreviewUpstreamFailure(name, ue.StatusCode, ue.RetryAfter, ue.StatusCode == 200)
}

func (s *Server) previewHandler(w http.ResponseWriter, r *http.Request, name string) {
	streams, username, _, _, found := s.State.PreviewAccountState(name)
	if !found {
		s.writeError(w, r, "Unknown account", 404)
		return
	}
	q := r.URL.Query()
	force := q.Get("refresh") == "1" || strings.EqualFold(q.Get("force"), "true")
	requested := clampIdx(parseQ(r), len(streams))
	idx := s.State.PickPreviewCandidate(name, streams, requested)
	// A cached alternate candidate avoids spending a TikTok resolve while
	// throttled; refresh only when the requested candidate is the only one left
	// or a refresh was explicitly requested.
	if s.State.PreviewNeedsRefresh(name, force) && (force || idx == requested) {
		res := s.State.RefreshPreviewStreams(r.Context(), name, force)
		if res.Refreshed && len(res.Streams) > 0 {
			streams = res.Streams
			requested = clampIdx(parseQ(r), len(streams))
			idx = s.State.PickPreviewCandidate(name, streams, requested)
		} else if res.Err != nil &&
			!errors.Is(res.Err, state.ErrPreviewRefreshCooldown) &&
			!errors.Is(res.Err, state.ErrPreviewRefreshThrottled) &&
			!errors.Is(res.Err, state.ErrPreviewRefreshCancelled) {
			s.State.Log("info", "Preview URL refresh skipped for "+username+": "+s.scrubText(res.Err.Error()))
		}
	}
	if len(streams) == 0 {
		if cooldown := s.State.PreviewMediaCooldownRemaining(name); cooldown > 0 {
			setRetryAfter(w, cooldown)
			s.writeError(w, r, "No stream available — check the account first", 503)
			return
		}
		s.writeError(w, r, "No stream available — check the account first", 409)
		return
	}
	sel := streams[idx]
	s.State.NotePreview(username)
	quoted := url.PathEscape(username)
	var mode, localURL string
	if sel.Format == "hls" {
		mode = "hls"
		localURL = fmt.Sprintf("/hls/%s/playlist.m3u8?q=%d", quoted, idx)
	} else {
		mode = "flv"
		localURL = fmt.Sprintf("/stream/%s?q=%d", quoted, idx)
	}
	if !isRemote(r) { // a phone cannot reach the PC's loopback preview ports
		localURL = s.previewStreamURL(localURL)
	}
	qualities := make([]map[string]any, len(streams))
	for i, st := range streams {
		qualities[i] = map[string]any{"label": st.Label, "format": st.Format}
	}
	s.writeJSON(w, r, 200, map[string]any{
		"mode":      mode,
		"url":       localURL,
		"quality":   sel.Label,
		"qualities": qualities,
		"username":  username,
	})
}

func (s *Server) streamHandler(w http.ResponseWriter, r *http.Request, name string) {
	streams, _, cookieIdx, found := s.State.PreviewAccount(name)
	if !found {
		s.writeError(w, r, "Unknown account", 404)
		return
	}
	if len(streams) == 0 {
		s.writeError(w, r, "No stream", 409)
		return
	}
	if cooldown := s.State.PreviewMediaCooldownRemaining(name); cooldown > 0 {
		setRetryAfter(w, cooldown)
		s.writeError(w, r, "Preview temporarily rate-limited", 503)
		return
	}
	idx := clampIdx(parseQ(r), len(streams))
	rawURL := streams[idx].URL
	if rawURL == "" {
		s.writeError(w, r, "No stream", 409)
		return
	}
	var gone, stalled atomic.Bool
	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	var firstMu sync.Mutex
	started := false
	var write func([]byte) error
	timer := time.AfterFunc(previewFirstByteTimeout, func() {
		firstMu.Lock()
		if !started {
			stalled.Store(true)
			cancel()
		}
		firstMu.Unlock()
	})
	defer timer.Stop()
	writeChunk := func(b []byte) error {
		firstMu.Lock()
		if !started {
			started = true
			timer.Stop()
			write, _ = s.chunkStart(w, r, "video/x-flv")
		}
		firstMu.Unlock()
		if err := write(b); err != nil {
			gone.Store(true)
			return err
		}
		return nil
	}
	fetcher := s.State.StreamFetcherFor(cookieIdx)
	err := fetcher.PipeFLV(streamCtx, rawURL, writeChunk,
		func() bool { return gone.Load() },
		func(n int) {
			s.State.Log("info", fmt.Sprintf("Preview: repaired %d timestamp jump(s) — live picture stays continuous.", n))
		},
		true)
	timer.Stop()
	cancel()
	firstMu.Lock()
	wasStarted := started
	firstMu.Unlock()
	if err == nil && !wasStarted && stalled.Load() && !gone.Load() {
		err = &stream.UpstreamError{
			StatusCode: http.StatusGatewayTimeout,
			Retryable:  true,
			Attempts:   1,
			URL:        rawURL,
		}
	}
	if err != nil && !gone.Load() {
		cooldown := s.notePreviewFailure(name, err)
		s.State.NotePreviewCandidateFailure(name, rawURL)
		if !wasStarted {
			setRetryAfter(w, cooldown)
			s.writeError(w, r, "Live preview unavailable", http.StatusBadGateway)
		}
		s.State.Log("error", "Live preview stream failed: "+s.scrubText(err.Error()))
	}
}

func (s *Server) hlsHandler(w http.ResponseWriter, r *http.Request, fullPath string) {
	parts := []string{}
	for _, p := range strings.Split(fullPath, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) < 3 {
		s.writeError(w, r, "Bad HLS path", 400)
		return
	}
	name, _ := url.PathUnescape(parts[1])
	kind := parts[2]
	streams, username, cookieIdx, found := s.State.PreviewAccount(name)
	if !found {
		s.writeError(w, r, "Unknown account", 404)
		return
	}
	idx := 0
	if len(streams) > 0 {
		idx = clampIdx(parseQ(r), len(streams))
	}
	fetcher := s.State.StreamFetcherFor(cookieIdx)

	switch kind {
	case "playlist.m3u8":
		if len(streams) == 0 {
			s.writeError(w, r, "No stream", 409)
			return
		}
		if cooldown := s.State.PreviewMediaCooldownRemaining(name); cooldown > 0 {
			setRetryAfter(w, cooldown)
			s.writeError(w, r, "Playlist unavailable", 503)
			return
		}
		rawURL := streams[idx].URL
		text, err := fetcher.FetchPlaylist(r.Context(), rawURL, username, idx)
		if err != nil {
			s.State.Log("error", "Playlist fetch failed for "+name+": "+s.scrubText(fmt.Sprintf("%T: %s", err, err.Error())))
			cooldown := s.notePreviewFailure(name, err)
			s.State.NotePreviewCandidateFailure(name, rawURL)
			setRetryAfter(w, cooldown)
			s.writeError(w, r, "Playlist unavailable", 502)
			return
		}
		s.writeBytes(w, r, 200, []byte(text), "application/vnd.apple.mpegurl", nil)
	case "asset":
		target := r.URL.Query().Get("u")
		if target == "" {
			s.writeError(w, r, "Missing url", 400)
			return
		}
		if cooldown := s.State.PreviewMediaCooldownRemaining(name); cooldown > 0 {
			setRetryAfter(w, cooldown)
			s.writeError(w, r, "Preview temporarily rate-limited", 503)
			return
		}
		if isM3U8Target(target) {
			if !stream.Allowed(target) {
				s.writeError(w, r, "Playlist unavailable", 502)
				return
			}
			text, err := fetcher.FetchPlaylist(r.Context(), target, username, idx)
			if err != nil {
				s.State.Log("error", "Variant playlist fetch failed for "+name+": "+s.scrubText(fmt.Sprintf("%T: %s", err, err.Error())))
				s.notePreviewFailure(name, err)
				s.writeError(w, r, "Playlist unavailable", 502)
				return
			}
			s.writeBytes(w, r, 200, []byte(text), "application/vnd.apple.mpegurl", nil)
			return
		}
		if !stream.Allowed(target) {
			s.writeError(w, r, "HLS asset unavailable", 502)
			return
		}
		// PipeAsset opens the upstream inside the callback loop, so delay chunk
		// headers until the first byte arrives: a connect-phase failure can
		// still be returned as a 502 JSON error instead of an empty 200.
		var writeLive func([]byte) error
		var started bool
		var gone atomic.Bool
		writeChunk := func(b []byte) error {
			if !started {
				started = true
				writeLive, _ = s.chunkStart(w, r, "video/mp2t")
			}
			if err := writeLive(b); err != nil {
				gone.Store(true)
				return err
			}
			return nil
		}
		err := fetcher.PipeAsset(r.Context(), target, writeChunk, func() bool { return gone.Load() })
		if err != nil && !gone.Load() {
			s.notePreviewFailure(name, err)
			if !started && len(streams) > 0 {
				s.State.NotePreviewCandidateFailure(name, streams[idx].URL)
			}
			s.State.Log("error", "HLS asset stream failed: "+s.scrubText(err.Error()))
			if !started {
				s.writeError(w, r, "HLS asset unavailable", 502)
				return
			}
		}
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

func isM3U8Target(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Path), ".m3u8")
}

var _ = tiktok.Stream{}
var _ = stream.Allowed
