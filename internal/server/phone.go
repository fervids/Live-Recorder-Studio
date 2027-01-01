package server

// Phone access: an opt-in second listener for the local network. A paired
// phone gets the same interface as the desktop, but only through this gate: it
// checks where the request came from, allows listed routes only, hides saved
// secrets and hands the rest to the desktop handlers. It is plain HTTP, so it
// is meant for a trusted home network.

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"
)

const (
	phoneAddr = "0.0.0.0:47800" // fixed so a phone's bookmark keeps working
	// phoneTokenFile is both the switch (present = on) and the secret every
	// paired phone holds, so deleting it turns access off and signs them out.
	phoneTokenFile = "phone.token"
	phoneCookie    = "lrs_phone"
	phonePairTries = 5
	// hiddenValue stands in for a saved secret in anything sent to a phone.
	hiddenValue = "••••••••"
)

// secretSettings would cross the network unencrypted, so a phone can replace
// or clear them but never read them.
var secretSettings = []string{"proxy", "webhook_url", "euler_api_key"}

type phoneAccess struct {
	srv   *http.Server
	addr  *net.TCPAddr
	token string
	code  string
	tries int
}

// StartPhoneAccess brings the listener back after a restart if it was on.
func (s *Server) StartPhoneAccess() {
	if _, err := os.Stat(s.phoneTokenPath()); err != nil {
		return
	}
	s.phoneMu.Lock()
	defer s.phoneMu.Unlock()
	if err := s.startPhoneLocked(); err != nil {
		s.State.Log("error", "Phone access could not start: "+err.Error())
	}
}

// ClosePhone stops the listener and keeps phones paired for the next start.
func (s *Server) ClosePhone() {
	s.phoneMu.Lock()
	defer s.phoneMu.Unlock()
	if s.phone != nil {
		_ = s.phone.srv.Close()
		s.phone = nil
	}
}

func (s *Server) phoneTokenPath() string {
	return filepath.Join(s.State.DataDir(), phoneTokenFile)
}

func (s *Server) startPhoneLocked() error {
	if s.phone != nil {
		return nil
	}
	raw, err := os.ReadFile(s.phoneTokenPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("could not read the pairing file")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		token = rand.Text()
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return err
	}
	addr := os.Getenv("TLR_PHONE_ADDR")
	if addr == "" {
		addr = phoneAddr
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		return errors.New("port 47800 is not available on this PC")
	}
	if err := os.WriteFile(s.phoneTokenPath(), []byte(token), 0o600); err != nil {
		_ = ln.Close()
		return errors.New("could not save the pairing file")
	}
	// No read or write timeout: live events and previews stay open.
	srv := &http.Server{
		Handler:           http.HandlerFunc(s.phoneHandler),
		ReadHeaderTimeout: 12 * time.Second,
	}
	s.phone = &phoneAccess{
		srv: srv, addr: ln.Addr().(*net.TCPAddr), token: token,
		code: fmt.Sprintf("%06d", n.Int64()),
	}
	go func() { _ = srv.Serve(ln) }()
	return nil
}

// ---------------------------------------------------------------------------
// Desktop API (loopback): GET and POST /api/phone
// ---------------------------------------------------------------------------

// lanIPs lists this PC's private IPv4 addresses, the default route's first.
func lanIPs() []string {
	var out []string
	add := func(ip net.IP) {
		if ip4 := ip.To4(); ip4 != nil && ip4.IsPrivate() && !slices.Contains(out, ip4.String()) {
			out = append(out, ip4.String())
		}
	}
	// A UDP "connection" sends nothing; it only picks the outgoing address.
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		add(c.LocalAddr().(*net.UDPAddr).IP)
		_ = c.Close()
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			add(n.IP)
		}
	}
	return out
}

func (s *Server) phoneStatus() map[string]any {
	s.phoneMu.Lock()
	defer s.phoneMu.Unlock()
	p := s.phone
	if p == nil {
		// A saved pairing file means access returns at the next start, so the
		// switch must stay on even when the port could not be opened.
		if _, err := os.Stat(s.phoneTokenPath()); err == nil {
			return map[string]any{"enabled": true, "error": "Phone access is not running: port 47800 was not available. Turn it off and on to try again."}
		}
		return map[string]any{"enabled": false}
	}
	hosts := []string{p.addr.IP.String()}
	if p.addr.IP.IsUnspecified() {
		hosts = lanIPs()
	}
	out := map[string]any{"enabled": true, "code": p.code, "locked": p.tries >= phonePairTries}
	urls := make([]string, len(hosts))
	for i, h := range hosts {
		urls[i] = "http://" + net.JoinHostPort(h, strconv.Itoa(p.addr.Port)) + "/"
	}
	if len(urls) == 0 {
		out["error"] = "Connect this PC to your network to get a phone address."
		return out
	}
	// The code rides in the fragment, which is never sent in a request line.
	link := urls[0] + "#" + p.code
	out["url"], out["other_urls"] = link, urls[1:]
	if code, err := qr.Encode(link, qr.M); err == nil {
		code.Scale = 6
		out["qr"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())
	}
	return out
}

func (s *Server) phoneSetHandler(w http.ResponseWriter, r *http.Request, ctx *reqCtx) {
	data, rerr := ctx.bodyObject()
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	enabled, ok := data["enabled"].(bool)
	if !ok {
		s.writeError(w, r, "enabled must be true or false", 400)
		return
	}
	if enabled {
		s.phoneMu.Lock()
		err := s.startPhoneLocked()
		s.phoneMu.Unlock()
		if err != nil {
			s.writeError(w, r, "Phone access could not start: "+err.Error()+".", 500)
			return
		}
		s.State.Log("info", "Phone access turned on.")
	} else {
		s.ClosePhone()
		if err := os.Remove(s.phoneTokenPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.writeError(w, r, "Phone access is closed, but paired phones could not be removed.", 500)
			return
		}
		s.State.Log("info", "Phone access turned off.")
	}
	s.writeJSON(w, r, 200, s.phoneStatus())
}

// ---------------------------------------------------------------------------
// What a phone may reach
// ---------------------------------------------------------------------------

// phoneRoutes is an allowlist: a route added to the desktop API stays closed to
// phones until it is listed. Left out on purpose: reading cookie values, the
// folder picker, raising the desktop window and phone access itself.
var phoneRoutes = func() map[string]bool {
	out := map[string]bool{"PUT /api/settings": true}
	for _, path := range []string{
		"/", "/index.html", "/favicon.svg", "/banner.png", "/app.js", "/styles.css",
		"/glass.js", "/glass.css", "/mica.css", "/mobile.js", "/mobile.css",
		"/api/bootstrap", "/api/accounts", "/api/settings", "/api/events", "/api/logs", "/api/health",
		"/api/update/status", "/api/update/notes",
		"/api/recordings", "/api/recordings/file", "/api/recordings/thumb", "/api/recordings/filmstrip",
		"/api/recordings/chat", "/api/recordings/metadata", "/api/recordings/scrub-proxy",
		"/api/recordings/export", "/api/stats", "/api/stats/export", "/api/request-stats",
		"/api/heavy-job", "/api/video/job", "/api/telemetry/status", "/api/feedback/replies",
		"/api/ui/heartbeat", "/api/euler-usage",
		"/api/cookie-gate", "/api/cookie-profiles", "/api/cookie-import/status",
	} {
		out["GET "+path] = true
	}
	for _, path := range []string{
		"/api/accounts", "/api/accounts/quick-add", "/api/accounts/quick-add-cancel",
		"/api/accounts/reorder", "/api/accounts/bulk-delete", "/api/accounts/bulk-auto-record",
		"/api/check-all", "/api/stop-all", "/api/retry", "/api/chat/watch",
		"/api/update/check", "/api/update/stage", "/api/update/install",
		"/api/euler-key", "/api/feedback", "/api/backup", "/api/logs/clear",
		"/api/request-stats/reset", "/api/ui/heartbeat", "/api/maintenance/retention",
		"/api/cookie-gate/ack", "/api/cookie-profiles",
		"/api/cookie-import/start", "/api/cookie-import/finish", "/api/cookie-import/cancel",
		"/api/recordings/scrub-proxy", "/api/recordings/delete", "/api/recordings/optimize",
		"/api/recordings/optimize-all", "/api/recordings/repair", "/api/recordings/reveal",
		"/api/recordings/play", "/api/video/trim", "/api/open-folder",
	} {
		out["POST "+path] = true
	}
	return out
}()

// phonePatterns are the routes that carry a name or number.
var phonePatterns = regexp.MustCompile(`^(GET /(vendor|stream|hls)/.+` +
	`|GET /api/preview/[^/]+` +
	`|(PATCH|DELETE) /api/accounts/[^/]+` +
	`|POST /api/accounts/[^/]+/(check|check-cookies|record|stop)` +
	`|(PATCH|DELETE) /api/cookie-profiles/[0-9]+)$`)

func phoneRouteAllowed(method, path string) bool {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	route := method + " " + path
	return phoneRoutes[route] || phonePatterns.MatchString(route)
}

type remoteKey struct{}

// isRemote reports whether a request came from a phone through phoneHandler.
func isRemote(r *http.Request) bool {
	v, _ := r.Context().Value(remoteKey{}).(bool)
	return v
}

// visibleSettings hides saved secrets from a phone.
func visibleSettings(r *http.Request, settings map[string]any) map[string]any {
	if !isRemote(r) {
		return settings
	}
	out := maps.Clone(settings)
	for _, k := range secretSettings {
		if v, _ := out[k].(string); v != "" {
			out[k] = hiddenValue
		}
	}
	return out
}

// phoneSettings drops from a phone's save what it may not change: the program
// the PC runs, the telemetry address, and secrets it only saw as hidden.
func phoneSettings(body []byte, current map[string]any) ([]byte, *requestError) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		return body, nil // the desktop handler reports malformed bodies
	}
	delete(raw, "ffmpeg_path")
	delete(raw, "telemetry_endpoint")
	for _, k := range secretSettings {
		if v, ok := rawString(raw[k]); ok && v == hiddenValue {
			delete(raw, k)
		}
	}
	// Opening a network path sends the PC's Windows login to that server.
	if dir, ok := rawString(raw["output_dir"]); ok &&
		strings.HasPrefix(strings.ReplaceAll(strings.TrimSpace(dir), "/", `\`), `\\`) {
		if dir != current["output_dir"] {
			return nil, errf(400, "Set a network output folder on your PC.")
		}
		delete(raw, "output_dir")
	}
	out, err := json.Marshal(raw)
	if err != nil {
		return nil, errf(400, "Malformed JSON body")
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Phone listener
// ---------------------------------------------------------------------------

// isLocalIP accepts only literal private, loopback and link-local addresses.
func isLocalIP(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

// phoneRequestAllowed rejects peers outside the local network, hostnames (DNS
// rebinding) and pages from any other origin.
func (s *Server) phoneRequestAllowed(r *http.Request) bool {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !isLocalIP(peer) {
		return false
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || !isLocalIP(host) || port != strconv.Itoa(s.expectedPort(r)) {
		return false
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "http://"+r.Host
}

func (s *Server) phonePaired(r *http.Request) bool {
	c, err := r.Cookie(phoneCookie)
	if err != nil {
		return false
	}
	s.phoneMu.Lock()
	defer s.phoneMu.Unlock()
	return s.phone != nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.phone.token)) == 1
}

func (s *Server) phoneHandler(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if !s.phoneRequestAllowed(r) {
		s.writeError(w, r, "Forbidden", 403)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/pair" {
		s.phonePair(w, r)
		return
	}
	if !s.phonePaired(r) {
		if r.Method == http.MethodGet && r.URL.Path == "/" {
			s.serveStatic(w, r, "phone.html")
			return
		}
		s.writeError(w, r, "Pair this phone with the code shown on your PC.", 401)
		return
	}
	if !phoneRouteAllowed(r.Method, r.URL.Path) {
		s.writeError(w, r, "Do this on your PC.", 404)
		return
	}
	// The checks above stand in for the desktop's loopback Host and Origin.
	local := r.Clone(context.WithValue(r.Context(), remoteKey{}, true))
	local.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(s.expectedPort(r)))
	local.Header.Del("Origin")
	if r.Method == http.MethodPut && r.URL.Path == "/api/settings" {
		body, rerr := readBodyBytes(r)
		if rerr == nil {
			body, rerr = phoneSettings(body, s.State.SettingsSnapshot())
		}
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
		local.Body = io.NopCloser(strings.NewReader(string(body)))
		local.ContentLength = int64(len(body))
	}
	s.serveHTTP(w, local)
}

func (s *Server) phonePair(w http.ResponseWriter, r *http.Request) {
	ctype, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if !strings.EqualFold(strings.TrimSpace(ctype), "application/json") {
		s.writeError(w, r, "Unsupported Media Type", 415)
		return
	}
	body, rerr := readBodyBytes(r)
	var data map[string]any
	if rerr == nil {
		data, rerr = (&reqCtx{body: body}).bodyObject()
	}
	if rerr != nil {
		s.fail(w, r, rerr)
		return
	}
	code, _ := data["code"].(string)
	s.phoneMu.Lock()
	p := s.phone
	if p == nil || p.tries >= phonePairTries {
		s.phoneMu.Unlock()
		s.writeError(w, r, "Pairing is locked. On your PC, turn Phone access off and on again.", 429)
		return
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(p.code)) != 1 {
		p.tries++
		s.phoneMu.Unlock()
		s.writeError(w, r, "That code is not right.", 401)
		return
	}
	p.tries = 0
	token := p.token
	s.phoneMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: phoneCookie, Value: token, Path: "/", MaxAge: 365 * 24 * 60 * 60,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	s.State.Log("info", "A phone was paired.")
	s.writeJSON(w, r, 200, map[string]any{"ok": true})
}
