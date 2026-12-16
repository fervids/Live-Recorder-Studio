// Package cookiehelper mirrors src/gui/webapp/cookie_import.py: it drives a
// private Microsoft Edge window with a temporary profile and the DevTools
// protocol enabled, lets the user sign in to TikTok, and reads the resulting
// cookies straight from that browser session over CDP.
//
// Only tiktok.com-family cookies are returned. Cookie values are never
// logged or sent anywhere by this package; they are handed directly to the
// caller (the local cookie store), exactly like the Python helper.
package cookiehelper

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
)

// LoginURL is the TikTok login page the helper window opens on.
const LoginURL = "https://www.tiktok.com/login/phone-or-email/email"

// SessionCookieName is the cookie whose presence means "logged in"
// (Python COOKIE_NAME).
const SessionCookieName = "sessionid"

// TikTokDomains are the cookie domains considered TikTok cookies
// (Python TIKTOK_DOMAINS).
var TikTokDomains = []string{"tiktok.com", "tiktokv.com", "tiktokcdn.com", "byteimg.com"}

// Sentinel errors mirroring the Python RuntimeError messages.
var (
	// ErrEdgeNotFound mirrors "Microsoft Edge was not found on this PC".
	ErrEdgeNotFound = errors.New("Microsoft Edge was not found on this PC")
	// ErrNotOpen mirrors the server finish handler's "The helper browser
	// is not open".
	ErrNotOpen = errors.New("The helper browser is not open")
	// ErrBrowserClosed mirrors read()'s "The helper browser was closed.
	// Start it again."
	ErrBrowserClosed = errors.New("The helper browser was closed. Start it again.")
	// ErrBrowserDidNotStart mirrors _target()'s "The helper browser did
	// not start in time".
	ErrBrowserDidNotStart = errors.New("The helper browser did not start in time")
	// ErrNotLoggedIn mirrors the server finish handler's "Log in to
	// TikTok in the helper window first".
	ErrNotLoggedIn = errors.New("Log in to TikTok in the helper window first")
)

const (
	defaultTargetTimeout = 12 * time.Second // Python _target deadline
	defaultTargetPoll    = 400 * time.Millisecond
	defaultHTTPTimeout   = time.Second // Python urlopen timeout=1
	defaultCDPTimeout    = 5 * time.Second
	defaultTerminateWait = 3 * time.Second
)

// Status is the safe public projection of a cookie-import session. It never
// carries cookie values (Python _cookie_import_public in server.py).
type Status struct {
	Active   bool   `json:"active"`
	LoggedIn bool   `json:"logged_in"`
	Count    int    `json:"count"`
	Error    string `json:"error,omitempty"`
	Port     int    `json:"port,omitempty"`
	URL      string `json:"url,omitempty"`
}

// procHandle abstracts the helper browser process (Python subprocess.Popen).
type procHandle interface {
	running() bool
	terminate() error
}

// execProc is the real procHandle backed by an *exec.Cmd.
type execProc struct {
	cmd     *osexec.Cmd
	done    chan struct{}
	waitFor time.Duration
}

func startExecProc(args []string) (procHandle, error) {
	if len(args) == 0 {
		return nil, errors.New("no browser command given")
	}
	cmd := osexec.Command(args[0], args[1:]...)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProc{cmd: cmd, done: make(chan struct{}), waitFor: defaultTerminateWait}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *execProc) running() bool {
	if p.cmd == nil || p.cmd.Process == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *execProc) terminate() error {
	if p.cmd == nil || p.cmd.Process == nil || !p.running() {
		return nil
	}
	// Process.Kill is TerminateProcess on Windows (matching Python's
	// proc.terminate() there) and SIGKILL elsewhere. Wait briefly for
	// exit so the temporary profile is unlocked before removal.
	err := p.cmd.Process.Kill()
	if err != nil && !p.running() {
		return nil
	}
	wait := p.waitFor
	if wait <= 0 {
		wait = defaultTerminateWait
	}
	select {
	case <-p.done:
	case <-time.After(wait):
	}
	if err != nil && !p.running() {
		return nil
	}
	return err
}

// Importer is one guided browser session for importing TikTok cookies
// (Python CookieImport). The zero-value fields below the exported surface
// are test seams settable by same-package tests.
type Importer struct {
	mu         sync.Mutex
	runtimeDir string

	proc       procHandle
	cdp        *cdpClient
	profile    string
	port       int
	startedAt  time.Time
	lastStatus Status

	// Test seams (unexported; set by same-package tests before use).
	edgePath       string // override for Edge discovery; used unchecked
	findEdge       func() string
	launch         func(args []string) (procHandle, error)
	fixedPort      int // 0 = pick a free port
	discoverTarget func(port int) (string, error)
	targetTimeout  time.Duration
	targetPoll     time.Duration
	cdpTimeout     time.Duration
	httpClient     *http.Client
	now            func() time.Time
}

// New creates an Importer whose temporary Edge profiles live under
// runtimeDir (Python: ensure_app_data_dir()/runtime). An empty runtimeDir
// defaults to <app-data>/runtime.
func New(runtimeDir string) *Importer {
	return &Importer{
		runtimeDir: strings.TrimSpace(runtimeDir),
		httpClient: &http.Client{
			Timeout:   defaultHTTPTimeout,
			Transport: &http.Transport{Proxy: nil},
		},
	}
}

// Start launches the helper browser (or, if one is already running, polls
// it and returns its status, mirroring the server's start handler). It
// creates a temporary profile under the runtime dir, waits for the
// DevTools target to appear (Python _target), attaches over CDP, and the
// browser opens on LoginURL via the launch argument. On any startup
// failure the browser and profile are torn down.
func (im *Importer) Start() (Status, error) {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.startLocked()
}

func (im *Importer) startLocked() (Status, error) {
	if im.activeLocked() {
		st := im.statusLocked()
		return st, nil
	}
	// Clear any stale exited session before launching a fresh one.
	im.teardownLocked()

	browser := im.edgePath
	if browser == "" {
		if im.findEdge != nil {
			browser = im.findEdge()
		} else {
			browser = findEdgePath()
		}
	}
	if browser == "" {
		return Status{Error: ErrEdgeNotFound.Error()}, ErrEdgeNotFound
	}

	port := im.fixedPort
	if port == 0 {
		p, err := freePort()
		if err != nil {
			return Status{}, fmt.Errorf("pick a debugger port: %w", err)
		}
		port = p
	}

	runtimeDir := im.runtimeDirOrDefault()
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return Status{}, fmt.Errorf("create runtime dir: %w", err)
	}
	profile := filepath.Join(runtimeDir,
		fmt.Sprintf("cookie-import-%d-%d", os.Getpid(), im.nowTime().Unix()))
	if err := os.MkdirAll(profile, 0o755); err != nil {
		return Status{}, fmt.Errorf("create helper profile dir: %w", err)
	}

	args := edgeArgs(browser, port, profile)
	launch := im.launch
	if launch == nil {
		launch = startExecProc
	}
	proc, err := launch(args)
	if err != nil {
		_ = os.RemoveAll(profile)
		return Status{}, fmt.Errorf("launch helper browser: %w", err)
	}
	im.proc = proc
	im.profile = profile
	im.port = port
	im.startedAt = im.nowTime()

	wsURL, err := im.discoverTargetLocked(port)
	if err != nil {
		im.teardownLocked()
		return Status{}, err
	}
	cdp, err := dialCDP(wsURL, im.cdpTimeoutOrDefault())
	if err != nil {
		im.teardownLocked()
		return Status{}, fmt.Errorf("attach to helper browser DevTools: %w", err)
	}
	im.cdp = cdp

	st := Status{Active: im.activeLocked(), Port: port, URL: LoginURL}
	im.lastStatus = st
	return st, nil
}

// Status polls the helper browser's cookies over CDP. logged_in is true
// when a sessionid cookie is present among the TikTok cookies; count is
// the number of TikTok cookies. When no browser is open it returns the
// inactive zero status; read failures are reported in Status.Error with
// Active still true (mirroring the server status handler).
func (im *Importer) Status() Status {
	im.mu.Lock()
	defer im.mu.Unlock()
	if !im.activeLocked() {
		im.lastStatus = Status{}
		return Status{}
	}
	return im.statusLocked()
}

func (im *Importer) statusLocked() Status {
	cookies, err := im.readCookiesLocked()
	if err != nil {
		st := Status{Active: true, Error: err.Error(), Port: im.port, URL: LoginURL}
		im.lastStatus = st
		return st
	}
	st := Status{
		Active:   true,
		LoggedIn: loggedIn(cookies),
		Count:    len(cookies),
		Port:     im.port,
		URL:      LoginURL,
	}
	im.lastStatus = st
	return st
}

// Finish reads the helper session's TikTok cookies and ALWAYS tears down
// the browser and its temporary profile, on success and on error alike.
// It returns cookie name -> value for tiktok-family cookies only; the
// caller assigns them to accounts. Not-logged-in yields ErrNotLoggedIn.
func (im *Importer) Finish() (map[string]any, Status, error) {
	im.mu.Lock()
	defer im.mu.Unlock()

	if !im.activeLocked() {
		im.teardownLocked()
		return nil, Status{Active: false, Error: ErrNotOpen.Error()}, ErrNotOpen
	}

	cookies, err := im.readCookiesLocked()
	if err != nil {
		st := Status{Active: false, Error: err.Error()}
		im.teardownLocked()
		return nil, st, err
	}

	st := Status{Active: false, LoggedIn: loggedIn(cookies), Count: len(cookies)}
	if !st.LoggedIn {
		st.Error = ErrNotLoggedIn.Error()
		im.teardownLocked()
		return nil, st, ErrNotLoggedIn
	}
	im.teardownLocked()
	return cookies, st, nil
}

// Cancel tears down the helper browser and profile. It is idempotent.
func (im *Importer) Cancel() {
	im.mu.Lock()
	defer im.mu.Unlock()
	im.teardownLocked()
}

// Stop is an alias for Cancel, mirroring Python CookieImport.stop() (used
// at shutdown by the server's stop_cookie_import).
func (im *Importer) Stop() { im.Cancel() }

// Active reports whether the helper browser process is running
// (Python CookieImport.active).
func (im *Importer) Active() bool {
	im.mu.Lock()
	defer im.mu.Unlock()
	return im.activeLocked()
}

func (im *Importer) activeLocked() bool {
	return im.proc != nil && im.proc.running()
}

func (im *Importer) teardownLocked() {
	cdp := im.cdp
	im.cdp = nil
	if cdp != nil {
		_ = cdp.close()
	}
	proc := im.proc
	profile := im.profile
	im.proc = nil
	im.profile = ""
	im.port = 0
	im.startedAt = time.Time{}
	im.lastStatus = Status{}
	if proc != nil && proc.running() {
		_ = proc.terminate()
	}
	if profile != "" {
		_ = os.RemoveAll(profile)
	}
}

// readCookiesLocked returns the interacted TikTok cookies from the helper
// session (Python CookieImport.read). It keeps one CDP attachment and
// reconnects once on a transport failure.
func (im *Importer) readCookiesLocked() (map[string]any, error) {
	if !im.activeLocked() {
		return nil, ErrBrowserClosed
	}
	result, err := im.callGetAllCookiesLocked()
	if err != nil {
		var perr *cdpProtocolError
		if errors.As(err, &perr) {
			return nil, err
		}
		// Transport failure: drop the attachment, rediscover, retry once.
		if im.cdp != nil {
			_ = im.cdp.close()
			im.cdp = nil
		}
		if !im.activeLocked() {
			return nil, ErrBrowserClosed
		}
		result, err = im.callGetAllCookiesLocked()
		if err != nil {
			return nil, err
		}
	}
	return parseCookiesResult(result)
}

func (im *Importer) callGetAllCookiesLocked() (rawResult, error) {
	if im.cdp == nil {
		wsURL, err := im.discoverTargetLocked(im.port)
		if err != nil {
			return nil, err
		}
		cdp, err := dialCDP(wsURL, im.cdpTimeoutOrDefault())
		if err != nil {
			return nil, fmt.Errorf("attach to helper browser DevTools: %w", err)
		}
		im.cdp = cdp
	}
	return im.cdp.call("Network.getAllCookies", nil)
}

func loggedIn(cookies map[string]any) bool {
	v, ok := cookies[SessionCookieName].(string)
	return ok && v != ""
}

func (im *Importer) runtimeDirOrDefault() string {
	if im.runtimeDir != "" {
		return im.runtimeDir
	}
	return filepath.Join(paths.AppDataDir(), "runtime")
}

func (im *Importer) nowTime() time.Time {
	if im.now != nil {
		return im.now()
	}
	return time.Now()
}

func (im *Importer) cdpTimeoutOrDefault() time.Duration {
	if im.cdpTimeout > 0 {
		return im.cdpTimeout
	}
	return defaultCDPTimeout
}

// findEdgePath mirrors Python _edge_path: PATH lookup first, then the
// standard install locations, then %LOCALAPPDATA%.
func findEdgePath() string {
	var candidates []string
	if found, err := osexec.LookPath("msedge"); err == nil && found != "" {
		candidates = append(candidates, found)
	}
	candidates = append(candidates,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
	)
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		candidates = append(candidates,
			filepath.Join(local, "Microsoft", "Edge", "Application", "msedge.exe"))
	} else {
		// Python expands %LOCALAPPDATA% via expandvars, leaving it
		// literal (and nonexistent) when unset.
		candidates = append(candidates, `%LOCALAPPDATA%\Microsoft\Edge\Application\msedge.exe`)
	}
	for _, candidate := range candidates {
		if fileExists(candidate) {
			return candidate
		}
	}
	return ""
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// edgeArgs builds the Edge launch arguments exactly like Python start():
// a throwaway profile, remote debugging on loopback, first-run and
// extension/background-networking noise disabled, opening the login URL.
// The debugger binds 127.0.0.1 explicitly and only the loopback Origin
// this process itself sends (see dialCDP) is allowed to connect, instead
// of the wildcard origin Python used.
func edgeArgs(browser string, port int, profile string) []string {
	return []string{
		browser,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		fmt.Sprintf("--remote-allow-origins=http://127.0.0.1:%d", port),
		LoginURL,
	}
}

// freePort mirrors Python _free_port: bind loopback port 0 and release it
// for the browser to claim.
func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

// isTikTokDomain mirrors Python's domain test: strip leading dots, then
// the domain must equal a TikTok domain or be a subdomain of one.
func isTikTokDomain(domain string) bool {
	d := strings.TrimLeft(domain, ".")
	for _, want := range TikTokDomains {
		if d == want || strings.HasSuffix(d, "."+want) {
			return true
		}
	}
	return false
}

// filterTikTokCookies mirrors the read() filter: TikTok-family domains
// only, non-empty values only, later duplicates win.
func filterTikTokCookies(cookies []cdpCookie) map[string]any {
	out := make(map[string]any, len(cookies))
	for _, c := range cookies {
		if c.Name == "" || c.Value == "" {
			continue
		}
		if !isTikTokDomain(c.Domain) {
			continue
		}
		out[c.Name] = c.Value
	}
	return out
}
