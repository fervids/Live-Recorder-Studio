package server

// Phone access: an opt-in second listener for the local network. It is a
// separate handler with its own few routes, never the desktop API, which stays
// on loopback. It is plain HTTP, so it is meant for a trusted home network.

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
)

const (
	phoneAddr = "0.0.0.0:47800" // fixed so a phone's bookmark keeps working
	// phoneTokenFile is both the switch (present = on) and the secret every
	// paired phone holds, so deleting it turns access off and signs them out.
	phoneTokenFile = "phone.token"
	phoneCookie    = "lrs_phone"
	phonePairTries = 5
)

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
	srv := &http.Server{
		Handler:           http.HandlerFunc(s.phoneHandler),
		ReadHeaderTimeout: 12 * time.Second,
		ReadTimeout:       30 * time.Second,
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
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if !s.phoneRequestAllowed(r) {
		s.writeError(w, r, "Forbidden", 403)
		return
	}
	var data map[string]any
	if r.Method == http.MethodPost {
		ctype, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
		if !strings.EqualFold(strings.TrimSpace(ctype), "application/json") {
			s.writeError(w, r, "Unsupported Media Type", 415)
			return
		}
		body, rerr := readBodyBytes(r)
		if rerr == nil {
			data, rerr = (&reqCtx{body: body}).bodyObject()
		}
		if rerr != nil {
			s.fail(w, r, rerr)
			return
		}
	}
	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /":
		s.serveStatic(w, r, "phone.html")
	case "POST /pair":
		s.phonePair(w, r, data)
	case "GET /api/creators", "POST /api/record", "POST /api/stop":
		if !s.phonePaired(r) {
			s.writeError(w, r, "Pair this phone with the code shown on your PC.", 401)
			return
		}
		if route == "GET /api/creators" {
			creators := []map[string]any{}
			for _, acc := range s.State.AccountsPublic(false) {
				creators = append(creators, phoneCreator(acc))
			}
			s.writeJSON(w, r, 200, map[string]any{"creators": creators})
			return
		}
		raw, _ := data["username"].(string)
		name := state.SanitizeUsername(raw)
		if name == "" || s.State.PublicAccount(name) == nil {
			s.writeError(w, r, "Creator not found", 404)
			return
		}
		if route == "POST /api/stop" {
			s.State.StopRecording(name)
			s.writeJSON(w, r, 200, map[string]any{"ok": true})
			return
		}
		s.State.StartRecording(name, false)
		// A new job sets its status from its own goroutine, so ask whether one
		// is running rather than reading the account's "recording" flag.
		started := slices.Contains(s.State.ActiveRecordingNames(), strings.ToLower(name))
		s.writeJSON(w, r, 200, map[string]any{"started": started})
	default:
		s.writeError(w, r, "Not found", 404)
	}
}

// phoneCreator is all a phone learns about an account.
func phoneCreator(acc map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"username", "nickname", "live", "recording", "job_status", "elapsed"} {
		out[k] = acc[k]
	}
	return out
}

func (s *Server) phonePair(w http.ResponseWriter, r *http.Request, data map[string]any) {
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
