// Package server is the Go counterpart of src/gui/webapp/server.py
// (Phase 1 routes: static UI, health, bootstrap, settings, accounts CRUD,
// stats, logs, SSE events, cookie-gate). Recorder/preview/stream/video/
// cookie-import routes land in later phases and answer 503 until then.
package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/cookiehelper"
	"github.com/fervids/Live-Recorder-Studio/internal/metrics"
	tiktokplatform "github.com/fervids/Live-Recorder-Studio/internal/platforms/tiktok"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/telemetry"
	"github.com/fervids/Live-Recorder-Studio/internal/updater"
	"github.com/fervids/Live-Recorder-Studio/internal/videoedit"
)

const (
	maxBodyBytes      = 1024 * 1024
	sseHeartbeatS     = 10
	sseMaxConnections = 16
	releasesURL       = "https://github.com/fervids/TikTokLiveRecorderStudio/releases"
)

type requestError struct {
	message string
	code    int
}

func (e *requestError) Error() string { return e.message }

func errf(code int, format string, args ...any) *requestError {
	return &requestError{message: fmt.Sprintf(format, args...), code: code}
}

type Server struct {
	State     *state.State
	WebFS     fs.FS // root is the web/ directory
	TestBuild bool
	AppRoot   string
	// NativeMica is true when the app window can show Windows' own Mica.
	NativeMica bool

	mu       sync.Mutex
	sseCount int

	// Auxiliary loopback origins for preview media, configured by main.go.
	originMu       sync.Mutex
	previewOrigins *previewOriginPool

	phoneMu sync.Mutex
	phone   *phoneAccess // nil while phone access is off

	qaMu      sync.Mutex
	qaCancels map[string]chan struct{}

	heavyMu       sync.Mutex
	heavy         map[string]*heavyJob
	heavyInflight map[string]string
	heavySem      chan struct{}

	// Phase 4: cookie import session, trim job manager, update notifier.
	Updater *updater.Manager
	// ReleaseNotes loads bundled release notes for a version (nil in tests).
	ReleaseNotes func(version string) string
	// OnSettingsSaved runs after settings are applied (updates auto-check).
	OnSettingsSaved func(settings map[string]any)
	// ActiveRecordings returns usernames currently recording; defaults to State.
	ActiveRecordings func() []string
	// ActiveRecordingPaths returns canonical paths currently being written;
	// defaults to State.
	ActiveRecordingPaths func() map[string]bool
	// OnShowWindow brings the app window forward (single-instance second
	// launch); nil in headless mode.
	OnShowWindow   func()
	cookieImporter *cookiehelper.Importer
	importMu       sync.Mutex
	trimManager    *videoedit.Manager
	whatsNew       map[string]any
}

// SetWhatsNew queues a release-notes welcome shown once on the next bootstrap
// (after the app version changed following an update).
func (s *Server) SetWhatsNew(info map[string]any) {
	s.mu.Lock()
	s.whatsNew = info
	s.mu.Unlock()
}

// ActiveRecordingNames returns the usernames currently recording.
func (s *Server) ActiveRecordingNames() []string {
	if s.ActiveRecordings != nil {
		return s.ActiveRecordings()
	}
	return s.State.ActiveRecordingNames()
}

func (s *Server) takeWhatsNew() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.whatsNew
	s.whatsNew = nil
	return w
}

func New(st *state.State, webFS fs.FS, testBuild bool, appRoot string) *Server {
	return &Server{
		State: st, WebFS: webFS, TestBuild: testBuild, AppRoot: appRoot,
		qaCancels:      map[string]chan struct{}{},
		heavy:          map[string]*heavyJob{},
		heavyInflight:  map[string]string{},
		heavySem:       make(chan struct{}, 3),
		cookieImporter: cookiehelper.New(filepath.Join(st.DataDir(), "runtime")),
		trimManager:    videoedit.NewTrimJobManager(),
	}
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

// ---------------------------------------------------------------------------
// Request plumbing (mirror _guard/_body/_check_host/_origin_*)
// ---------------------------------------------------------------------------

type reqCtx struct {
	body []byte
}

func (s *Server) expectedPort(r *http.Request) int {
	if v := r.Context().Value(http.LocalAddrContextKey); v != nil {
		if addr, ok := v.(*net.TCPAddr); ok {
			return addr.Port
		}
	}
	return 0
}

func (s *Server) checkHost(r *http.Request) *requestError {
	host := r.Host
	if host == "" {
		if r.Proto == "HTTP/1.0" {
			return nil
		}
		return errf(400, "Missing or invalid Host")
	}
	if strings.TrimSpace(host) == "" {
		return errf(400, "Missing or invalid Host")
	}
	host = strings.TrimSpace(host)
	if strings.Contains(host, "@") {
		return errf(400, "Missing or invalid Host")
	}
	h, portStr, err := net.SplitHostPort(host)
	if err != nil {
		// No port present: Python gets hostname with port=None → mismatch.
		h = strings.Trim(host, "[]")
		if h == "" || strings.ContainsAny(h, "/?#") {
			return errf(400, "Invalid Host")
		}
		return errf(403, "Forbidden Host")
	}
	if strings.ContainsAny(h, "/?#") {
		return errf(400, "Invalid Host")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return errf(400, "Invalid Host")
	}
	hn := strings.ToLower(h)
	if hn != "127.0.0.1" && hn != "localhost" && hn != "::1" {
		return errf(403, "Forbidden Host")
	}
	if port != s.expectedPort(r) {
		return errf(403, "Forbidden Host")
	}
	return nil
}

func (s *Server) originAllowed(r *http.Request, origin string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil {
		return false
	}
	if u.Scheme != "http" || u.User != nil {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return false
	}
	hn := strings.ToLower(u.Hostname())
	if hn != "127.0.0.1" && hn != "localhost" && hn != "::1" {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port != s.expectedPort(r) {
		return false
	}
	return true
}

// readBodyBytes mirrors _read_body_bytes limits (Go's server has already
// dechunked and validated Content-Length syntax; the size cap and chunked
// rejection are preserved).
func readBodyBytes(r *http.Request) ([]byte, *requestError) {
	for _, te := range r.TransferEncoding {
		if strings.Contains(strings.ToLower(te), "chunked") {
			return nil, errf(411, "Length Required")
		}
	}
	if r.ContentLength < 0 {
		return nil, errf(411, "Length Required")
	}
	if r.ContentLength > maxBodyBytes {
		return nil, errf(413, "Payload Too Large")
	}
	if r.ContentLength == 0 || r.Body == nil {
		return []byte{}, nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, r.ContentLength))
	if err != nil || int64(len(body)) != r.ContentLength {
		return nil, errf(400, "Incomplete request body")
	}
	return body, nil
}

// guard mirrors _guard(): drain body, host check, origin, content-type.
func (s *Server) guard(r *http.Request) (*reqCtx, *requestError) {
	body, rerr := readBodyBytes(r)
	if rerr != nil {
		return nil, rerr
	}
	if herr := s.checkHost(r); herr != nil {
		return nil, herr
	}
	if origin := r.Header.Get("Origin"); origin != "" && !s.originAllowed(r, origin) {
		return nil, errf(403, "Forbidden origin")
	}
	// Python checks `is not None`: any present Content-Type must be JSON.
	if vals, ok := r.Header["Content-Type"]; ok && len(vals) > 0 {
		ctype := strings.ToLower(strings.Split(vals[0], ";")[0])
		if strings.TrimSpace(ctype) != "application/json" {
			return nil, errf(415, "Unsupported Media Type")
		}
	}
	return &reqCtx{body: body}, nil
}

// bodyObject mirrors _body().
func (c *reqCtx) bodyObject() (map[string]any, *requestError) {
	if len(c.body) == 0 {
		return map[string]any{}, nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(c.body))
	if err := dec.Decode(&v); err != nil {
		return nil, errf(400, "Malformed JSON body")
	}
	// Reject trailing data / oversized exponents like Python's parser+finite check.
	if dec.More() {
		return nil, errf(400, "Malformed JSON body")
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, errf(400, "JSON body must be an object")
	}
	if !allFinite(m) {
		return nil, errf(400, "Malformed JSON body")
	}
	return m, nil
}

func allFinite(v any) bool {
	switch t := v.(type) {
	case float64:
		return t == t && t <= 1.7976931348623157e308 && t >= -1.7976931348623157e308
	case []any:
		for _, e := range t {
			if !allFinite(e) {
				return false
			}
		}
	case map[string]any:
		for _, e := range t {
			if !allFinite(e) {
				return false
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Response helpers (mirror _send/_json/_error/_origin_headers)
// ---------------------------------------------------------------------------

func (s *Server) writeBytes(w http.ResponseWriter, r *http.Request, code int, body []byte, ctype string, extra map[string]string) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	if origin := r.Header.Get("Origin"); origin != "" {
		addVaryOrigin(h)
		if s.originAllowed(r, origin) {
			h.Set("Access-Control-Allow-Origin", origin)
		}
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	w.WriteHeader(code)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func jsonBytes(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	s.writeBytes(w, r, code, jsonBytes(v), "application/json", nil)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, message string, code int) {
	if code == 0 {
		code = 400
	}
	s.writeJSON(w, r, code, map[string]any{"error": message})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, rerr *requestError) {
	s.writeError(w, r, rerr.message, rerr.code)
}

// ---------------------------------------------------------------------------
// Top-level dispatch
// ---------------------------------------------------------------------------

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if rec := recover(); rec != nil {
			s.State.Log("error", fmt.Sprintf("Request failed: %v", rec))
			s.writeError(w, r, "Internal server error", 500)
		}
	}()
	switch r.Method {
	case http.MethodGet:
		s.doGet(w, r)
	case http.MethodHead:
		if herr := s.checkHost(r); herr != nil {
			s.fail(w, r, herr)
			return
		}
		if r.URL.Path == "/api/recordings/file" {
			s.recordingFileHandler(w, r)
			return
		}
		if r.URL.Path == "/api/recordings/scrub-proxy" {
			s.scrubProxyGetHandler(w, r)
			return
		}
		if isPreviewRoute(r.URL.Path) && (!s.previewPoolActive() || isRemote(r)) {
			s.dispatchPreview(w, r)
			return
		}
		s.writeError(w, r, "Not found", 404)
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		ctx, gerr := s.guard(r)
		if gerr != nil {
			s.fail(w, r, gerr)
			return
		}
		switch r.Method {
		case http.MethodPost:
			s.doPost(w, r, ctx)
		case http.MethodPut:
			s.doPut(w, r, ctx)
		case http.MethodPatch:
			s.doPatch(w, r, ctx)
		case http.MethodDelete:
			s.doDelete(w, r, ctx)
		}
	case http.MethodOptions:
		// Python do_OPTIONS: host check, then an explicit 405 (never a
		// CORS preflight advertisement to other origins). The only exception
		// is a preview-route preflight when auxiliary stream origins exist.
		if herr := s.checkHost(r); herr != nil {
			s.fail(w, r, herr)
			return
		}
		if s.previewPoolActive() && isPreviewRoute(r.URL.Path) {
			s.handlePreviewPreflight(w, r)
			return
		}
		w.Header().Set("Allow", "GET, HEAD, POST, PUT, PATCH, DELETE")
		s.writeError(w, r, "Method Not Allowed", 405)
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

// ---------------------------------------------------------------------------
// Static web assets
// ---------------------------------------------------------------------------

var staticAllowlist = map[string]bool{
	"/app.js": true, "/styles.css": true, "/favicon.svg": true, "/banner.png": true,
	"/glass.css": true, "/glass.js": true, "/mica.css": true,
	"/mobile.css": true, "/mobile.js": true,
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request, rel string) {
	clean := path.Clean("/" + rel)
	name := strings.TrimPrefix(clean, "/")
	if name == "" || strings.Contains(name, "..") {
		s.writeError(w, r, "Not found", 404)
		return
	}
	data, err := fs.ReadFile(s.WebFS, name)
	if err != nil {
		s.writeError(w, r, "Not found", 404)
		return
	}
	ctype := mime.TypeByExtension(path.Ext(name))
	switch path.Ext(name) {
	case ".js":
		ctype = "application/javascript"
	case ".html":
		ctype = "text/html; charset=utf-8"
	case ".css":
		ctype = "text/css; charset=utf-8"
	case "":
		ctype = "application/octet-stream"
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	s.writeBytes(w, r, 200, data, ctype, nil)
}

// ---------------------------------------------------------------------------
// Shared payloads
// ---------------------------------------------------------------------------

func (s *Server) updateStatus() map[string]any {
	if s.Updater != nil {
		return s.Updater.Status()
	}
	return map[string]any{
		"version":      state.Version,
		"state":        "idle",
		"available":    false,
		"latest":       "",
		"tag":          "",
		"notes":        "",
		"url":          releasesURL,
		"published_at": "",
		"error":        "",
	}
}

// updateNotesHandler serves release notes for a specific version (or for the
// latest available/current version when version is omitted). Notes come from
// the update feed first, then from the notes bundled with this build.
func (s *Server) updateNotesHandler(w http.ResponseWriter, r *http.Request) {
	version := strings.TrimPrefix(strings.TrimSpace(r.URL.Query().Get("version")), "v")
	st := s.updateStatus()
	notes := ""
	urlStr := releasesURL
	pubAt := ""
	if version == "" {
		if available, _ := st["available"].(bool); available {
			version = strings.TrimPrefix(fmt.Sprint(st["latest"]), "v")
			notes, _ = st["notes"].(string)
			if u, ok := st["url"].(string); ok && u != "" {
				urlStr = u
			}
			pubAt, _ = st["published_at"].(string)
		} else {
			version = state.Version
		}
	}
	if notes == "" && s.Updater != nil {
		notes = s.Updater.NotesFor(version)
	}
	if notes == "" && s.ReleaseNotes != nil {
		notes = s.ReleaseNotes(version)
	}
	if version == "" {
		version = state.Version
	}
	s.writeJSON(w, r, 200, map[string]any{
		"version": version, "notes": notes, "url": urlStr, "published_at": pubAt,
	})
}

func (s *Server) writeRecordingUpdateBlock(w http.ResponseWriter, r *http.Request, active []string) {
	s.writeJSON(w, r, 409, map[string]any{
		"error":      "Recording in progress — updating will end your recordings.",
		"code":       "recordings_active",
		"recordings": active,
		"count":      len(active),
	})
}

func (s *Server) bootstrap(r *http.Request) map[string]any {
	var whatsNew map[string]any
	if !isRemote(r) { // shown once, on the PC
		whatsNew = s.takeWhatsNew()
	}
	logs := s.State.Logs()
	if len(logs) > 150 {
		logs = logs[len(logs)-150:]
	}
	logMaps := make([]map[string]any, len(logs))
	for i, e := range logs {
		logMaps[i] = map[string]any{"ts": e.TS, "level": e.Level, "message": e.Message}
	}
	allRecordings := s.recordingEntries()
	var storageBytes int64
	for _, e := range allRecordings {
		storageBytes += e.Size
	}
	firstRecordings := allRecordings
	if len(firstRecordings) > 60 {
		firstRecordings = firstRecordings[:60]
	}
	return map[string]any{
		"version":       state.Version,
		"update":        s.updateStatus(),
		"whats_new":     whatsNew,
		"test_build":    s.TestBuild,
		"native_mica":   s.NativeMica && !isRemote(r),
		"remote":        isRemote(r),
		"accounts":      s.State.AccountsPublic(true),
		"settings":      visibleSettings(r, s.State.SettingsSnapshot()),
		"stats":         s.State.StatsPublic(),
		"recordings":    firstRecordings,
		"storage_bytes": storageBytes,
		"logs":          logMaps,
		"storage":       s.State.StorageStatus(),
		"telemetry":     s.State.TelemetryPublic(),
		"discord":       s.State.DiscordPublic(),
	}
}

// ---------------------------------------------------------------------------
// GET
// ---------------------------------------------------------------------------

func (s *Server) doGet(w http.ResponseWriter, r *http.Request) {
	if herr := s.checkHost(r); herr != nil {
		s.fail(w, r, herr)
		return
	}
	p := r.URL.Path
	switch {
	case p == "/" || p == "/index.html":
		s.serveStatic(w, r, "index.html")
	case p == "/loading":
		s.serveStatic(w, r, "loading.html")
	case strings.HasPrefix(p, "/vendor/") || staticAllowlist[p]:
		s.serveStatic(w, r, strings.TrimPrefix(p, "/"))
	case p == "/api/bootstrap":
		s.writeJSON(w, r, 200, s.bootstrap(r))
	case p == "/api/accounts":
		s.writeJSON(w, r, 200, map[string]any{"accounts": s.State.AccountsPublic(true)})
	case p == "/api/settings":
		s.writeJSON(w, r, 200, map[string]any{"settings": visibleSettings(r, s.State.SettingsSnapshot())})
	case p == "/api/phone":
		s.writeJSON(w, r, 200, s.phoneStatus())
	case p == "/api/update/status":
		s.writeJSON(w, r, 200, map[string]any{"update": s.updateStatus()})
	case p == "/api/update/notes":
		s.updateNotesHandler(w, r)
	case p == "/api/recordings":
		s.recordingsListHandler(w, r)
	case p == "/api/recordings/thumb":
		s.recordingThumbHandler(w, r)
	case p == "/api/recordings/filmstrip":
		s.recordingFilmstripHandler(w, r)
	case p == "/api/recordings/chat":
		s.recordingChatHandler(w, r)
	case p == "/api/recordings/metadata":
		s.recordingMetadataHandler(w, r)
	case p == "/api/recordings/scrub-proxy":
		s.scrubProxyGetHandler(w, r)
	case p == "/api/recordings/file":
		s.recordingFileHandler(w, r)
	case p == "/api/heavy-job":
		s.heavyJobHandler(w, r)
	case p == "/api/stats":
		s.writeJSON(w, r, 200, s.State.StatsPublic())
	case p == "/api/stats/export":
		s.statsExport(w, r)
	case p == "/api/recordings/export":
		s.recordingsExport(w, r)
	case p == "/api/logs":
		logs := s.State.Logs()
		logMaps := make([]map[string]any, len(logs))
		for i, e := range logs {
			logMaps[i] = map[string]any{"ts": e.TS, "level": e.Level, "message": e.Message}
		}
		s.writeJSON(w, r, 200, map[string]any{"logs": logMaps})
	case p == "/api/events":
		s.events(w, r)
	case p == "/api/health":
		out := map[string]any{"ok": true, "version": state.Version, "test_build": s.TestBuild}
		for k, v := range s.State.HealthPublic() {
			out[k] = v
		}
		s.writeJSON(w, r, 200, out)
	case p == "/api/telemetry/status":
		s.writeJSON(w, r, 200, s.State.TelemetryPublic())
	case p == "/api/feedback/replies":
		s.feedbackRepliesHandler(w, r)
	case p == "/api/ui/heartbeat":
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/euler-usage":
		s.eulerUsageHandler(w, r)
	case p == "/api/request-stats":
		counts := metrics.Snapshot()
		num := func(k string) float64 {
			if v, ok := counts[k].(float64); ok {
				return v
			}
			return 0
		}
		saved := num("batch_skipped") + num("batch_skipped_recording") + num("batch_skipped_scheduled")
		adaptive := 1.0
		if v, ok := counts["adaptive_factor"].(float64); ok {
			adaptive = v
		}
		s.writeJSON(w, r, 200, map[string]any{
			"counts":          counts,
			"full_checks":     num("checks_full"),
			"skipped_checks":  saved,
			"estimated_saved": saved,
			"rate_limit_hits": num("rate_limit_hits"),
			"p95_latency_ms":  num("p95_latency_ms"),
			"adaptive_factor": adaptive,
			"outcome_count":   num("outcome_count"),
		})
	case p == "/api/cookie-gate":
		s.writeJSON(w, r, 200, map[string]any{"show": s.State.CookieGateNeeded()})
	case p == "/api/cookie-profiles":
		s.writeJSON(w, r, 200, map[string]any{"profiles": s.State.CookieProfilesPublic()})
	case p == "/api/cookie-import/status":
		s.cookieImportStatusHandler(w, r)
	case p == "/api/video/job":
		s.videoJobHandler(w, r)
	case strings.HasPrefix(p, "/api/cookie-profiles/"):
		s.cookieProfileGet(w, r, strings.TrimPrefix(p, "/api/cookie-profiles/"))
	case strings.HasPrefix(p, "/api/preview/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(p, "/api/preview/"))
		s.previewHandler(w, r, name)
	case strings.HasPrefix(p, "/stream/"), strings.HasPrefix(p, "/hls/"):
		// Once auxiliary preview origins exist, the main origin serves no
		// media: clients must use the absolute URL from /api/preview.
		if s.previewPoolActive() && !isRemote(r) {
			s.writeError(w, r, "Not found", 404)
			return
		}
		s.dispatchPreview(w, r)
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

func (s *Server) cookieProfileGet(w http.ResponseWriter, r *http.Request, rawIndex string) {
	index, err := strconv.Atoi(rawIndex)
	if err != nil {
		s.writeError(w, r, "Invalid profile index", 400)
		return
	}
	for _, entry := range s.State.CookieProfilesPublic() {
		if entry["index"] == index {
			accounts, _ := entry["accounts"].([]string)
			if accounts == nil {
				accounts = []string{}
			}
			s.writeJSON(w, r, 200, map[string]any{"profile": map[string]any{
				"index":       index,
				"name":        entry["name"],
				"source":      entry["source"],
				"has_session": entry["has_session"],
				"accounts":    accounts,
			}})
			return
		}
	}
	s.writeError(w, r, "Profile not found", 404)
}

func csvCell(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case bool:
		if t {
			return "True"
		}
		return "False"
	default:
		return fmt.Sprint(v)
	}
}

func (s *Server) statsExport(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	if kind != "summary" && kind != "sessions" && kind != "samples" {
		kind = "summary"
	}
	stats := s.State.StatsPublic()
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	switch kind {
	case "sessions":
		_ = cw.Write([]string{"username", "start", "end", "seconds", "status", "output"})
		if logArr, ok := stats["sessions_log"].([]map[string]any); ok {
			for _, sess := range logArr {
				_ = cw.Write([]string{csvCell(sess["username"]), csvCell(sess["start"]), csvCell(sess["end"]), csvCell(sess["seconds"]), csvCell(sess["status"]), csvCell(sess["output"])})
			}
		}
	case "samples":
		_ = cw.Write([]string{"username", "timestamp", "viewers"})
		if per, ok := stats["per_account"].(map[string]any); ok {
			names := []string{}
			for n := range per {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, name := range names {
				data, _ := per[name].(map[string]any)
				if samples, ok := data["samples"].([]any); ok {
					for _, smp := range samples {
						if pair, ok := smp.([]int64); ok && len(pair) > 1 {
							_ = cw.Write([]string{name, csvCell(pair[0]), csvCell(pair[1])})
						}
					}
				}
			}
		}
	default:
		_ = cw.Write([]string{"username", "sessions", "seconds", "peak_viewers", "last_viewers", "samples"})
		if per, ok := stats["per_account"].(map[string]any); ok {
			names := []string{}
			for n := range per {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, name := range names {
				data, _ := per[name].(map[string]any)
				_ = cw.Write([]string{name, csvCell(data["sessions"]), csvCell(data["seconds"]), csvCell(data["peak_viewers"]), csvCell(data["last_viewers"]), csvCell(data["sample_count"])})
			}
		}
	}
	cw.Flush()
	body := append([]byte{0xEF, 0xBB, 0xBF}, buf.Bytes()...)
	s.writeBytes(w, r, 200, body, "text/csv; charset=utf-8", map[string]string{
		"Content-Disposition": fmt.Sprintf(`attachment; filename="stats-%s.csv"`, kind),
	})
}

func (s *Server) recordingsExport(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	cw := csv.NewWriter(&buf)
	_ = cw.Write([]string{"name", "path", "size", "mtime", "status"})
	for _, e := range s.recordingsLib().List() {
		_ = cw.Write([]string{
			csvCell(e.Name), csvCell(e.Path), csvCell(e.Size), csvCell(e.MTime), csvCell(e.Status),
		})
	}
	cw.Flush()
	body := append([]byte{0xEF, 0xBB, 0xBF}, buf.Bytes()...)
	s.writeBytes(w, r, 200, body, "text/csv; charset=utf-8", map[string]string{
		"Content-Disposition": `attachment; filename="recordings.csv"`,
	})
}

// ---------------------------------------------------------------------------
// SSE (mirror _events)
// ---------------------------------------------------------------------------

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.sseCount >= sseMaxConnections {
		s.mu.Unlock()
		s.writeError(w, r, "Too many event subscribers", 429)
		return
	}
	s.sseCount++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.sseCount--
		s.mu.Unlock()
	}()

	q := s.State.Subscribe()
	defer s.State.Unsubscribe(q)

	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, r, "Event stream unavailable", 503)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("Connection", "keep-alive")
	if origin := r.Header.Get("Origin"); origin != "" {
		addVaryOrigin(h)
		if s.originAllowed(r, origin) {
			h.Set("Access-Control-Allow-Origin", origin)
		}
	}
	w.WriteHeader(200)
	write := func(b []byte) bool {
		if _, err := w.Write(b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !write([]byte("retry: 2000\n\n")) {
		return
	}
	hello := []byte("event: hello\ndata: " + string(jsonBytes(map[string]any{"ok": true, "version": state.Version})) + "\n\n")
	if !write(hello) {
		return
	}
	ticker := time.NewTicker(sseHeartbeatS * time.Second)
	defer ticker.Stop()
	for {
		if len(q) >= cap(q) {
			_ = write([]byte("event: overflow\ndata: {\"error\":\"event queue full\"}\n\n"))
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.State.ShutdownCh():
			return
		case msg := <-q:
			if !write([]byte("data: " + string(jsonBytes(msg)) + "\n\n")) {
				return
			}
		case <-ticker.C:
			if !write([]byte(": ping\n\n")) {
				return
			}
		}
	}
}

// ---------------------------------------------------------------------------
// POST
// ---------------------------------------------------------------------------

func accountNameFromPath(p, prefix string) string {
	rest := strings.TrimPrefix(p, prefix)
	if u, err := url.PathUnescape(rest); err == nil {
		rest = u
	}
	return state.SanitizeUsername(rest)
}

func accountNamesFromBody(data map[string]any) ([]string, bool) {
	raw, ok := data["names"].([]any)
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(raw))
	for _, item := range raw {
		str, ok := item.(string)
		if !ok {
			return nil, false
		}
		names = append(names, str)
	}
	return names, true
}

func (s *Server) doPost(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	p := r.URL.Path
	body := func() (map[string]any, *requestError) { return ctx.bodyObject() }

	switch {
	case p == "/api/accounts":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		rawName := pythonLikeStr(data["username"])
		name := rawName
		if !strings.Contains(rawName, "://") {
			name = state.SanitizeUsername(rawName)
		}
		acc := s.State.AddAccount(name)
		if acc == nil {
			s.writeError(w, r, "Invalid username", 400)
			return
		}
		if uname, _ := acc["username"].(string); uname != "" {
			go func() { _, _ = s.State.CheckAccount(uname, false) }()
		}
		s.writeJSON(w, r, 200, map[string]any{"account": acc})
	case p == "/api/accounts/quick-add":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		usernameAny, isStr := data["username"].(string)
		if !isStr || strings.TrimSpace(usernameAny) == "" {
			s.writeError(w, r, "Username is required", 400)
			return
		}
		input := strings.TrimSpace(usernameAny)
		rawToken := ""
		if v, ok := data["cancel_token"].(string); ok {
			rawToken = v
		} else if v, ok := data["cancelToken"].(string); ok {
			rawToken = v
		}
		token := strings.TrimSpace(rawToken)
		if len([]rune(token)) > 120 {
			token = string([]rune(token)[:120])
		}
		var cancelCh chan struct{}
		if token != "" {
			cancelCh = make(chan struct{})
			s.qaMu.Lock()
			s.qaCancels[token] = cancelCh
			s.qaMu.Unlock()
			defer func() {
				s.qaMu.Lock()
				delete(s.qaCancels, token)
				s.qaMu.Unlock()
			}()
		}
		var account map[string]any
		var added bool
		var errStr string
		if roomID := tiktokplatform.ParseRoomID(input); roomID != "" {
			account, added, errStr = s.State.QuickAddRoomID(roomID, cancelCh)
		} else {
			account, added, errStr = s.State.QuickAddAndResolve(input, cancelCh)
		}
		if account == nil {
			s.writeError(w, r, "Invalid username", 400)
			return
		}
		live := false
		if v, ok := account["live"].(bool); ok {
			live = v
		}
		var errVal any
		if errStr != "" {
			errVal = errStr
		}
		s.writeJSON(w, r, 200, map[string]any{
			"account": account,
			"added":   added,
			"live":    live,
			"error":   errVal,
		})
	case p == "/api/accounts/quick-add-cancel":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		rawToken := ""
		if v, ok := data["cancel_token"].(string); ok {
			rawToken = v
		} else if v, ok := data["cancelToken"].(string); ok {
			rawToken = v
		}
		token := strings.TrimSpace(rawToken)
		if len([]rune(token)) > 120 {
			token = string([]rune(token)[:120])
		}
		if token != "" {
			s.qaMu.Lock()
			ch, ok := s.qaCancels[token]
			if !ok {
				ch = make(chan struct{})
				s.qaCancels[token] = ch
			}
			s.qaMu.Unlock()
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/accounts/reorder":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		orderRaw, ok := data["order"].([]any)
		if !ok {
			s.writeError(w, r, "order must be a list of usernames", 400)
			return
		}
		order := make([]string, 0, len(orderRaw))
		for _, who := range orderRaw {
			str, ok := who.(string)
			if !ok {
				s.writeError(w, r, "order must be a list of usernames", 400)
				return
			}
			order = append(order, str)
		}
		s.State.Reorder(order)
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/accounts/bulk-delete":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		names, ok := accountNamesFromBody(data)
		if !ok {
			s.writeError(w, r, "names must be a list of usernames", 400)
			return
		}
		removed := s.State.RemoveAccounts(names)
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "removed": removed})
	case p == "/api/accounts/bulk-auto-record":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		names, ok := accountNamesFromBody(data)
		if !ok {
			s.writeError(w, r, "names must be a list of usernames", 400)
			return
		}
		enabledRaw, present := data["enabled"]
		if !present {
			s.writeError(w, r, "enabled must be true or false", 400)
			return
		}
		updated := s.State.SetAutoRecordMany(names, pythonStrBool(enabledRaw))
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "updated": updated})
	case p == "/api/euler-key":
		s.eulerKeyHandler(w, r, ctx)
	case p == "/api/phone":
		s.phoneSetHandler(w, r, ctx)
	case p == "/api/check-all":
		if s.State.Scheduler() == nil || !s.State.Scheduler().CheckAll() {
			s.writeError(w, r, "Check all is cooling down. Please wait 65 seconds.", 429)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/update/check":
		if s.Updater != nil {
			s.writeJSON(w, r, 200, map[string]any{"update": s.Updater.StartCheck(state.Version, true)})
		} else {
			s.writeJSON(w, r, 200, map[string]any{"update": s.updateStatus()})
		}
	case p == "/api/update/stage":
		// Download and apply the signed update without restarting the app.
		// Never stage while recordings are running: the delta swaps files next
		// to the running recorder.
		if _, rerr := body(); rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		if s.Updater == nil {
			s.writeError(w, r, "Signed updates are not available in this build.", 503)
			return
		}
		if active := s.ActiveRecordingNames(); len(active) > 0 {
			s.writeRecordingUpdateBlock(w, r, active)
			return
		}
		if err := s.Updater.Stage(context.Background()); err != nil {
			if errors.Is(err, updater.ErrInstallUnavailable) {
				s.writeError(w, r, "Signed updates are not available in this build.", 409)
				return
			}
			s.writeError(w, r, "Could not download the update right now. Try again later.", 500)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "ready": true})
	case p == "/api/update/install":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		if s.Updater == nil {
			s.writeError(w, r, "Signed updates are not available in this build.", 503)
			return
		}
		// Restarting ends every active recording. Require an explicit override
		// before continuing so nobody loses a live capture by accident.
		if active := s.ActiveRecordingNames(); len(active) > 0 && data["force"] != true {
			s.writeRecordingUpdateBlock(w, r, active)
			return
		}
		// Background context: the download outlives this request, and the
		// relaunch happens after the response so the UI sees success first.
		if err := s.Updater.Install(context.Background()); err != nil {
			if errors.Is(err, updater.ErrInstallUnavailable) {
				s.writeError(w, r, "Signed updates are not available in this build. Open the release page to update manually.", 409)
				return
			}
			s.writeError(w, r, "Update install failed. Open the release page to update manually.", 500)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "installed": true})
		go func() {
			time.Sleep(600 * time.Millisecond)
			s.Updater.NotifyInstalled()
		}()
	case p == "/api/chat/watch":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		name, _ := data["username"].(string)
		s.State.WatchChat(state.SanitizeUsername(name))
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/stop-all":
		s.State.StopAll()
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/retry":
		data, rerr := body()
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		name := state.SanitizeUsername(fmt.Sprint(data["username"]))
		acc := s.State.StartRecording(name, false)
		if acc == nil {
			s.writeError(w, r, "Account not found", 404)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"account": acc})
	case p == "/api/logs/clear":
		// Python does not parse the body here (guard drains it only).
		s.State.ClearLogs()
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/request-stats/reset":
		metrics.Reset()
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/ui/heartbeat":
		if _, rerr := body(); rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/feedback":
		s.feedbackHandler(w, r, ctx)
	case p == "/api/ui/show":
		if _, rerr := body(); rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		if s.OnShowWindow == nil {
			s.writeError(w, r, "No window to show", 503)
			return
		}
		s.OnShowWindow()
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
	case p == "/api/cookie-gate/ack":
		if _, rerr := body(); rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		s.State.AckCookieGate()
		s.writeJSON(w, r, 200, map[string]any{"ok": true, "show": false})
	case p == "/api/cookie-profiles":
		s.cookieProfilesPostHandler(w, r, ctx)
	case strings.HasPrefix(p, "/api/cookie-profiles/") && strings.HasSuffix(p, "/reveal"):
		rawIndex := strings.TrimSuffix(strings.TrimPrefix(p, "/api/cookie-profiles/"), "/reveal")
		s.cookieProfileRevealHandler(w, r, ctx, rawIndex)
	case strings.HasPrefix(p, "/api/cookie-profiles"):
		s.writeError(w, r, "Not found", 404)
	case p == "/api/cookie-import/start":
		s.cookieImportStartHandler(w, r, ctx)
	case p == "/api/cookie-import/finish":
		s.cookieImportFinishHandler(w, r, ctx)
	case p == "/api/cookie-import/cancel":
		s.cookieImportCancelHandler(w, r, ctx)
	case strings.HasPrefix(p, "/api/cookie-import/"):
		s.writeError(w, r, "Not found", 404)
	case p == "/api/recordings/scrub-proxy":
		s.scrubProxyPostHandler(w, r, ctx)
	case p == "/api/recordings/delete":
		s.recordingDeleteHandler(w, r, ctx)
	case p == "/api/recordings/optimize":
		s.recordingOptimizeHandler(w, r, ctx)
	case p == "/api/recordings/optimize-all":
		s.recordingOptimizeAllHandler(w, r, ctx)
	case p == "/api/recordings/repair":
		s.recordingRepairHandler(w, r, ctx)
	case p == "/api/video/trim":
		s.trimHandler(w, r, ctx)
	case p == "/api/maintenance/retention":
		s.retentionHandler(w, r, ctx)
	case p == "/api/backup":
		s.backupHandler(w, r, ctx)
	case p == "/api/recordings/reveal":
		s.recordingRevealHandler(w, r, ctx)
	case p == "/api/recordings/play":
		s.recordingPlayHandler(w, r, ctx)
	case p == "/api/open-folder":
		s.openFolderHandler(w, r, ctx)
	case p == "/api/pick-folder":
		s.pickFolderHandler(w, r, ctx)
	case strings.HasPrefix(p, "/api/recordings/") || strings.HasPrefix(p, "/api/video/") || strings.HasPrefix(p, "/api/maintenance/"):
		s.writeError(w, r, "Recording management is not available in this build yet", 503)
	case strings.HasPrefix(p, "/api/accounts/"):
		rest := strings.TrimPrefix(p, "/api/accounts/")
		parts := strings.Split(rest, "/")
		if len(parts) == 2 {
			name := accountNameFromPath(p[:len(p)-len(parts[1])-1], "/api/accounts/")
			switch parts[1] {
			case "check":
				acc, _ := s.State.CheckAccount(name, false)
				s.writeJSON(w, r, 200, map[string]any{"account": acc})
			case "check-cookies":
				status, err := s.State.CheckCookieHealth(name)
				if err != nil {
					s.writeError(w, r, err.Error(), 400)
					return
				}
				s.writeJSON(w, r, 200, map[string]any{"cookie_status": status, "account": s.State.PublicAccount(name)})
			case "record":
				s.writeJSON(w, r, 200, map[string]any{"account": s.State.StartRecording(name, false)})
			case "stop":
				s.State.StopRecording(name)
				s.writeJSON(w, r, 200, map[string]any{"ok": true, "account": s.State.PublicAccount(name)})
			default:
				s.writeError(w, r, "Not found", 404)
			}
			return
		}
		s.writeError(w, r, "Not found", 404)
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

// POST /api/feedback forwards a short in-app note to the telemetry service so
// it lands in the maintainer's admin dashboard. It shares the anonymous install
// ID and endpoint with telemetry and refuses when telemetry is off.
func (s *Server) feedbackHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	pub := s.State.TelemetryPublic()
	if telemetry.EnvDisabled() || pub["disabled_by_build"] == true ||
		pub["enabled_setting"] == false || !s.State.SettingBool("telemetry_enabled", true) {
		s.writeError(w, r, "Feedback needs telemetry enabled.", 409)
		return
	}
	installID, _ := pub["install_id"].(string)
	installID = strings.TrimSpace(installID)
	if installID == "" {
		s.writeError(w, r, "Feedback needs telemetry enabled.", 409)
		return
	}
	category, _ := data["category"].(string)
	category = strings.ToLower(strings.TrimSpace(category))
	switch category {
	case "bug", "idea", "question", "other":
	default:
		category = "other"
	}
	message, _ := data["message"].(string)
	message = strings.TrimSpace(message)
	if message == "" {
		s.writeError(w, r, "Write a message first.", 400)
		return
	}
	if runes := []rune(message); len(runes) > 1000 {
		message = string(runes[:1000])
	}
	// TelemetryPublic resolves the same endpoint as the telemetry client
	// (setting, then TLR_TELEMETRY_ENDPOINT, then DefaultEndpoint), so feedback
	// always follows the collector this install is actually using.
	endpoint := ""
	if ep, ok := pub["endpoint"].(string); ok {
		endpoint = strings.TrimSpace(ep)
	}
	if endpoint == "" {
		endpoint = strings.TrimSpace(s.State.SettingString("telemetry_endpoint"))
	}
	if endpoint == "" {
		endpoint = telemetry.DefaultEndpoint
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		s.writeError(w, r, "Feedback service is not configured.", 503)
		return
	}
	payload, err := json.Marshal(map[string]string{
		"install_id": installID,
		"category":   category,
		"message":    message,
	})
	if err != nil {
		s.writeError(w, r, "Could not send feedback.", 500)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost,
		endpoint+"/api/telemetry/feedback", bytes.NewReader(payload))
	if err != nil {
		s.writeError(w, r, "Could not send feedback.", 503)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LiveRecorderStudio-Telemetry/1")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		s.writeError(w, r, "Could not reach the feedback service. Try again later or use GitHub Issues.", 503)
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if msg, ok := out["error"].(string); ok && msg != "" {
			s.writeError(w, r, cleanFeedbackError(msg), resp.StatusCode)
			return
		}
		s.writeJSON(w, r, 200, map[string]any{"ok": true})
		return
	}
	msg := ""
	if out != nil {
		msg, _ = out["error"].(string)
	}
	if msg == "" {
		msg = fmt.Sprintf("Feedback service returned HTTP %d.", resp.StatusCode)
	}
	s.writeError(w, r, cleanFeedbackError(msg), resp.StatusCode)
}

func cleanFeedbackError(msg string) string {
	msg = strings.TrimSpace(msg)
	if r := []rune(msg); len(r) > 240 {
		msg = string(r[:240])
	}
	if msg == "" {
		return "Could not send feedback. Try again later or use GitHub Issues."
	}
	return msg
}

// GET /api/feedback/replies fetches replies to this install's feedback from the
// telemetry service. Telemetry-off or any upstream failure yields an empty list
// so the UI never has to handle an error.
func (s *Server) feedbackRepliesHandler(w http.ResponseWriter, r *http.Request) {
	empty := func() { s.writeJSON(w, r, 200, map[string]any{"replies": []any{}}) }
	pub := s.State.TelemetryPublic()
	if telemetry.EnvDisabled() || pub["disabled_by_build"] == true ||
		pub["enabled_setting"] == false || !s.State.SettingBool("telemetry_enabled", true) {
		empty()
		return
	}
	installID, _ := pub["install_id"].(string)
	installID = strings.TrimSpace(installID)
	if installID == "" {
		empty()
		return
	}
	endpoint := ""
	if ep, ok := pub["endpoint"].(string); ok {
		endpoint = strings.TrimSpace(ep)
	}
	if endpoint == "" {
		endpoint = strings.TrimSpace(s.State.SettingString("telemetry_endpoint"))
	}
	if endpoint == "" {
		endpoint = telemetry.DefaultEndpoint
	}
	endpoint = strings.TrimRight(endpoint, "/")
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		empty()
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet,
		endpoint+"/api/telemetry/replies?install_id="+url.QueryEscape(installID), nil)
	if err != nil {
		empty()
		return
	}
	req.Header.Set("User-Agent", "LiveRecorderStudio-Telemetry/1")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		empty()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		empty()
		return
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		empty()
		return
	}
	var out struct {
		Replies []struct {
			ID         float64 `json:"id"`
			FeedbackID float64 `json:"feedback_id"`
			Message    string  `json:"message"`
			CreatedAt  float64 `json:"created_at"`
		} `json:"replies"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		empty()
		return
	}
	replies := make([]map[string]any, 0, len(out.Replies))
	for _, item := range out.Replies {
		if item.ID < 1 || strings.TrimSpace(item.Message) == "" {
			continue
		}
		replies = append(replies, map[string]any{
			"id":          int64(item.ID),
			"feedback_id": int64(item.FeedbackID),
			"message":     item.Message,
			"created_at":  int64(item.CreatedAt),
		})
	}
	s.writeJSON(w, r, 200, map[string]any{"replies": replies})
}

// ---------------------------------------------------------------------------
// PATCH / DELETE
// ---------------------------------------------------------------------------

func pythonStrBool(v any) bool {
	var s string
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s = strings.ToLower(t)
	case float64:
		if t == float64(int64(t)) {
			s = strconv.FormatInt(int64(t), 10)
		} else {
			s = strconv.FormatFloat(t, 'g', -1, 64)
		}
	default:
		s = strings.ToLower(fmt.Sprint(v))
	}
	switch s {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func (s *Server) doPatch(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/cookie-profiles/") {
		s.cookieProfilePatchHandler(w, r, ctx, strings.TrimPrefix(p, "/api/cookie-profiles/"))
		return
	}
	if !strings.HasPrefix(p, "/api/accounts/") {
		s.writeError(w, r, "Not found", 404)
		return
	}
	name := accountNameFromPath(p, "/api/accounts/")
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	data = copyMap(data)
	if v, present := data["priority"]; present {
		// Token-level strictness (mirrors _strict_integer): 1.0 / true reject.
		rawMap := map[string]json.RawMessage{}
		_ = json.Unmarshal(ctx.body, &rawMap)
		iv, ok := strictIntRaw(rawMap["priority"])
		if !ok {
			s.writeError(w, r, "priority must be an integer", 400)
			return
		}
		data["priority"] = iv
		_ = v
	}
	if v, present := data["auto_record"]; present {
		s.State.SetAutoRecord(name, pythonStrBool(v))
	}
	acc := s.State.UpdateAccount(name, data)
	if acc == nil {
		s.writeError(w, r, "Account not found", 404)
		return
	}
	s.writeJSON(w, r, 200, map[string]any{"ok": true, "account": acc})
}

// pythonLikeStr mirrors Python str(value) for JSON scalars (None → "").
func pythonLikeStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'g', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (s *Server) doDelete(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/cookie-profiles/") {
		s.cookieProfileDeleteHandler(w, r, strings.TrimPrefix(p, "/api/cookie-profiles/"))
		return
	}
	if !strings.HasPrefix(p, "/api/accounts/") {
		s.writeError(w, r, "Not found", 404)
		return
	}
	name := accountNameFromPath(p, "/api/accounts/")
	s.State.RemoveAccount(name)
	s.writeJSON(w, r, 200, map[string]any{"ok": true})
}
