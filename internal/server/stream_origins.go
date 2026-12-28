package server

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// previewCORSExposeHeaders lists response headers hls.js/mpegts.js may read
// from a cross-origin preview fetch.
const previewCORSExposeHeaders = "Content-Length, Content-Range, Accept-Ranges, Content-Type"

// previewOriginPool holds the loopback origins dedicated to preview media.
// Chromium caps HTTP/1.1 at 6 connections per origin; spreading players over
// several 127.0.0.1 ports gives each origin its own connection pool while the
// page, API and SSE stay on the main origin.
type previewOriginPool struct {
	mainOrigin string // normalized, e.g. "http://127.0.0.1:54321"
	origins    []string
	load       []int64 // active preview requests per origin
	next       int     // round-robin cursor / tie-breaker
	mu         sync.Mutex
}

// normalizeOrigin strips a trailing slash and any path, and ensures an http
// scheme, so "127.0.0.1:1234/" and "http://127.0.0.1:1234" compare equal.
func normalizeOrigin(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.Host == "" || u.User != nil {
		return ""
	}
	return "http://" + strings.ToLower(u.Host)
}

// SetPreviewOrigins configures the main page origin and the auxiliary origins
// serving /stream/ and /hls/. When streamOrigins is empty the pool is cleared
// and previewHandler returns legacy relative URLs again. Call before serving.
func (s *Server) SetPreviewOrigins(mainOrigin string, streamOrigins []string) {
	p := &previewOriginPool{mainOrigin: normalizeOrigin(mainOrigin)}
	seen := map[string]bool{}
	for _, raw := range streamOrigins {
		o := normalizeOrigin(raw)
		if o == "" || seen[o] || o == p.mainOrigin {
			continue
		}
		seen[o] = true
		p.origins = append(p.origins, o)
	}
	p.load = make([]int64, len(p.origins))
	s.originMu.Lock()
	s.previewOrigins = p
	s.originMu.Unlock()
}

func (s *Server) previewOriginPoolSnapshot() *previewOriginPool {
	s.originMu.Lock()
	defer s.originMu.Unlock()
	return s.previewOrigins
}

func (s *Server) previewPoolActive() bool {
	p := s.previewOriginPoolSnapshot()
	return p != nil && len(p.origins) > 0 && p.mainOrigin != ""
}

// previewStreamURL turns a relative preview path into an absolute URL on the
// least-loaded auxiliary origin (round-robin on ties). With no pool configured
// it returns the relative path unchanged.
func (s *Server) previewStreamURL(rel string) string {
	p := s.previewOriginPoolSnapshot()
	if p == nil || len(p.origins) == 0 || p.mainOrigin == "" {
		return rel
	}
	p.mu.Lock()
	best := p.next % len(p.origins)
	for i := 1; i < len(p.origins); i++ {
		idx := (p.next + i) % len(p.origins)
		if p.load[idx] < p.load[best] {
			best = idx
		}
	}
	p.next = (best + 1) % len(p.origins)
	origin := p.origins[best]
	p.mu.Unlock()
	return origin + rel
}

// trackPreviewLoad increments the auxiliary origin's active-request counter
// for the duration of one media request, so subsequent allocations balance
// against live FLV pipes / HLS segment bursts.
func (s *Server) trackPreviewLoad(r *http.Request) func() {
	p := s.previewOriginPoolSnapshot()
	if p == nil || len(p.origins) == 0 {
		return func() {}
	}
	idx := -1
	host := normalizeOrigin("http://" + r.Host)
	if host != "" {
		for i, o := range p.origins {
			if o == host {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		return func() {}
	}
	p.mu.Lock()
	p.load[idx]++
	p.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if p.load[idx] > 0 {
				p.load[idx]--
			}
			p.mu.Unlock()
		})
	}
}

func addVaryOrigin(h http.Header) {
	for _, v := range strings.Split(h.Get("Vary"), ",") {
		if strings.EqualFold(strings.TrimSpace(v), "Origin") {
			return
		}
	}
	h.Add("Vary", "Origin")
}

// previewCORSOrigin returns the configured main origin when the request's
// Origin matches it exactly; otherwise CORS headers must be omitted.
func (s *Server) previewCORSOrigin(r *http.Request) string {
	p := s.previewOriginPoolSnapshot()
	if p == nil || p.mainOrigin == "" {
		return ""
	}
	if normalizeOrigin(r.Header.Get("Origin")) != p.mainOrigin {
		return ""
	}
	return p.mainOrigin
}

// setPreviewCORS applies CORS response headers for cross-origin preview media
// fetches, and Vary: Origin for any request carrying an Origin header.
func (s *Server) setPreviewCORS(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" {
		addVaryOrigin(w.Header())
	}
	if allow := s.previewCORSOrigin(r); allow != "" {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", allow)
		h.Set("Access-Control-Expose-Headers", previewCORSExposeHeaders)
	}
}

// handlePreviewPreflight answers an OPTIONS request on a preview route.
func (s *Server) handlePreviewPreflight(w http.ResponseWriter, r *http.Request) {
	s.setPreviewCORS(w, r)
	if s.previewCORSOrigin(r) != "" {
		h := w.Header()
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Range")
		h.Set("Access-Control-Max-Age", "600")
	}
	w.WriteHeader(http.StatusNoContent)
}

func isPreviewRoute(p string) bool {
	return strings.HasPrefix(p, "/stream/") || strings.HasPrefix(p, "/hls/")
}

func (s *Server) dispatchPreview(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/stream/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(p, "/stream/"))
		s.streamHandler(w, r, name)
	case strings.HasPrefix(p, "/hls/"):
		s.hlsHandler(w, r, p)
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

// PreviewOriginHandler returns the restricted handler bound to the auxiliary
// loopback listeners. It serves only /stream/ and /hls/ (GET/HEAD) plus their
// OPTIONS preflight; every other route returns 404.
func (s *Server) PreviewOriginHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isPreviewRoute(r.URL.Path) {
			s.writeError(w, r, "Not found", 404)
			return
		}
		if herr := s.checkHost(r); herr != nil {
			s.fail(w, r, herr)
			return
		}
		switch r.Method {
		case http.MethodOptions:
			s.handlePreviewPreflight(w, r)
		case http.MethodGet, http.MethodHead:
			s.setPreviewCORS(w, r)
			done := s.trackPreviewLoad(r)
			defer done()
			s.dispatchPreview(w, r)
		default:
			s.writeError(w, r, "Not found", 404)
		}
	})
}
