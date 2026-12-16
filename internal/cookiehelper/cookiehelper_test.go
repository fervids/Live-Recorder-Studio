package cookiehelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// --- fakes -----------------------------------------------------------------

type fakeProc struct {
	mu     sync.Mutex
	alive  bool
	killed bool
	terms  int
}

func (p *fakeProc) running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.alive
}

func (p *fakeProc) terminate() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.killed = true
	p.terms++
	p.alive = false
	return nil
}

func (p *fakeProc) crash() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.alive = false
}

func (p *fakeProc) termCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.terms
}

func (p *fakeProc) wasKilled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killed
}

type fakeLauncher struct {
	mu    sync.Mutex
	args  [][]string
	procs []*fakeProc
}

func (l *fakeLauncher) launch(args []string) (procHandle, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	cp := append([]string(nil), args...)
	l.args = append(l.args, cp)
	p := &fakeProc{alive: true}
	l.procs = append(l.procs, p)
	return p, nil
}

func (l *fakeLauncher) calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.args)
}

func (l *fakeLauncher) proc(i int) *fakeProc {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.procs[i]
}

func (l *fakeLauncher) lastArgs() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.args[len(l.args)-1]...)
}

// fakeCDP is a loopback stand-in for Edge's DevTools HTTP endpoint and
// page websocket. It scripts Network.getAllCookies responses and emits
// one unsolicited DevTools event before each response (which the client
// must skip).
type fakeCDP struct {
	mu      sync.Mutex
	cookies []cdpCookie
	methods []string
	port    int
	ln      net.Listener
	srv     *http.Server
}

func startFakeCDP(t *testing.T) *fakeCDP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCDP{port: ln.Addr().(*net.TCPAddr).Port, ln: ln}
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/devtools/page/1", f.port)

	mux := http.NewServeMux()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		targets := []map[string]any{
			{"type": "other", "webSocketDebuggerUrl": "ws://127.0.0.1:1/nope"},
			{"type": "page", "webSocketDebuggerUrl": ""},
			{"type": "page", "webSocketDebuggerUrl": wsURL, "url": LoginURL},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(targets)
	})
	mux.Handle("/devtools/page/1", websocket.Handler(func(ws *websocket.Conn) {
		for {
			var req struct {
				ID     int             `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := websocket.JSON.Receive(ws, &req); err != nil {
				return
			}
			f.mu.Lock()
			f.methods = append(f.methods, req.Method)
			cookies := append([]cdpCookie(nil), f.cookies...)
			f.mu.Unlock()

			// Unsolicited event first: clients must skip non-matching ids.
			_ = websocket.JSON.Send(ws, map[string]any{
				"method": "Network.dataReceived",
				"params": map[string]any{"dataLength": 3},
			})
			if req.Method == "Network.getAllCookies" {
				_ = websocket.JSON.Send(ws, map[string]any{
					"id":     req.ID,
					"result": map[string]any{"cookies": cookies},
				})
			} else {
				_ = websocket.JSON.Send(ws, map[string]any{
					"id":    req.ID,
					"error": map[string]any{"code": -32601, "message": "fake: method not found"},
				})
			}
		}
	}))

	f.srv = &http.Server{Handler: mux}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(func() { _ = f.srv.Close() })
	return f
}

func (f *fakeCDP) setCookies(cookies []cdpCookie) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cookies = append([]cdpCookie(nil), cookies...)
}

func (f *fakeCDP) calledMethods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.methods...)
}

func newTestImporter(t *testing.T, fake *fakeCDP, launcher *fakeLauncher) *Importer {
	t.Helper()
	im := New(t.TempDir())
	im.edgePath = `C:\fake\Microsoft\Edge\Application\msedge.exe`
	im.launch = launcher.launch
	im.fixedPort = fake.port
	im.targetTimeout = 2 * time.Second
	im.targetPoll = 10 * time.Millisecond
	im.cdpTimeout = 2 * time.Second
	t.Cleanup(im.Cancel)
	return im
}

func profileFromArgs(t *testing.T, args []string) string {
	t.Helper()
	for _, a := range args {
		if strings.HasPrefix(a, "--user-data-dir=") {
			return strings.TrimPrefix(a, "--user-data-dir=")
		}
	}
	t.Fatalf("no --user-data-dir in args %v", args)
	return ""
}

func mustStart(t *testing.T, im *Importer) Status {
	t.Helper()
	st, err := im.Start()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !st.Active {
		t.Fatalf("Start returned inactive status %+v", st)
	}
	return st
}

// --- pure helpers ----------------------------------------------------------

func TestEdgeArgs(t *testing.T) {
	args := edgeArgs(`C:\Edge\msedge.exe`, 9333, `C:\tmp\profile-x`)
	want := []string{
		`C:\Edge\msedge.exe`,
		"--remote-debugging-port=9333",
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=C:\\tmp\\profile-x",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--remote-allow-origins=http://127.0.0.1:9333",
		LoginURL,
	}
	if len(args) != len(want) {
		t.Fatalf("args = %v, want %v", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("args[%d] = %q, want %q (all: %v)", i, args[i], want[i], args)
		}
	}
}

func TestFilterTikTokCookies(t *testing.T) {
	in := []cdpCookie{
		{Name: "sessionid", Value: "s1", Domain: ".tiktok.com"},
		{Name: "sessionid_ss", Value: "s2", Domain: "www.tiktok.com"},
		{Name: "ttwid", Value: "s3", Domain: "tiktok.com"},
		{Name: "odin_tt", Value: "s4", Domain: "api.tiktokv.com"},
		{Name: "cdn", Value: "s5", Domain: ".tiktokcdn.com"},
		{Name: "img", Value: "s6", Domain: "p16.byteimg.com"},
		{Name: "google", Value: "no", Domain: ".google.com"},
		{Name: "evil1", Value: "no", Domain: "nottiktok.com"},
		{Name: "evil2", Value: "no", Domain: "tiktok.com.evil.com"},
		{Name: "evil3", Value: "no", Domain: "evil-tiktok.com"},
		{Name: "empty", Value: "", Domain: ".tiktok.com"},
		{Name: "", Value: "noname", Domain: ".tiktok.com"},
		{Name: "ttwid", Value: "s3b", Domain: "tiktok.com"}, // later wins
	}
	got := filterTikTokCookies(in)
	want := map[string]any{
		"sessionid": "s1", "sessionid_ss": "s2", "ttwid": "s3b",
		"odin_tt": "s4", "cdn": "s5", "img": "s6",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("got[%q] = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
}

func TestPickPageTarget(t *testing.T) {
	targets := []debugTarget{
		{Type: "other", WebSocketDebuggerURL: "ws://x/1"},
		{Type: "page", WebSocketDebuggerURL: ""},
		{Type: "page", WebSocketDebuggerURL: "ws://127.0.0.1:9/devtools/page/1"},
		{Type: "page", WebSocketDebuggerURL: "ws://second"},
	}
	got, ok := pickPageTarget(targets)
	if !ok || got != "ws://127.0.0.1:9/devtools/page/1" {
		t.Fatalf("pickPageTarget = %q,%v", got, ok)
	}
	if _, ok := pickPageTarget(nil); ok {
		t.Fatal("pickPageTarget(nil) ok = true")
	}
}

func TestStatusJSONShape(t *testing.T) {
	b, err := json.Marshal(Status{Active: true, LoggedIn: true, Count: 3, Port: 9222, URL: LoginURL})
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{`"active":true`, `"logged_in":true`, `"count":3`, `"port":9222`, `"url":` + strconvQuote(LoginURL)} {
		if !strings.Contains(s, want) {
			t.Fatalf("status json %s missing %s", s, want)
		}
	}
	if strings.Contains(s, "error") {
		t.Fatalf("status json %s unexpectedly contains error key", s)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// --- lifecycle -------------------------------------------------------------

func TestStatusNotStarted(t *testing.T) {
	im := New(t.TempDir())
	st := im.Status()
	if st.Active || st.LoggedIn || st.Count != 0 || st.Error != "" {
		t.Fatalf("status = %+v, want inactive zero", st)
	}
	if im.Active() {
		t.Fatal("Active() = true before Start")
	}
}

func TestStartEdgeNotFound(t *testing.T) {
	im := New(t.TempDir())
	im.findEdge = func() string { return "" }
	_, err := im.Start()
	if !errors.Is(err, ErrEdgeNotFound) {
		t.Fatalf("Start err = %v, want ErrEdgeNotFound", err)
	}
	if err.Error() != "Microsoft Edge was not found on this PC" {
		t.Fatalf("Start err = %q", err.Error())
	}
	if im.Active() {
		t.Fatal("Active() = true after failed Start")
	}
}

func TestStatusLoggedInOut(t *testing.T) {
	fake := startFakeCDP(t)
	launcher := &fakeLauncher{}
	im := newTestImporter(t, fake, launcher)

	fake.setCookies([]cdpCookie{
		{Name: "ttwid", Value: "v1", Domain: ".tiktok.com"},
		{Name: "sessionid_ss", Value: "v2", Domain: "www.tiktok.com"},
		{Name: "other", Value: "vx", Domain: ".google.com"},
	})
	st := mustStart(t, im)
	if st.Port != fake.port || st.URL != LoginURL {
		t.Fatalf("start status = %+v, want port %d url %s", st, fake.port, LoginURL)
	}
	if !im.Active() {
		t.Fatal("Active() = false after Start")
	}

	// Double Start while active: no second launch, returns live status.
	st2 := mustStart(t, im)
	if launcher.calls() != 1 {
		t.Fatalf("launcher calls = %d after double Start, want 1", launcher.calls())
	}
	if st2.LoggedIn || st2.Count != 2 {
		t.Fatalf("double-start status = %+v, want logged_in=false count=2", st2)
	}

	poll := im.Status()
	if !poll.Active || poll.LoggedIn || poll.Count != 2 || poll.Error != "" {
		t.Fatalf("status (no sessionid) = %+v, want active/not-logged-in/count=2", poll)
	}
	if poll.Port != fake.port {
		t.Fatalf("status port = %d, want %d", poll.Port, fake.port)
	}

	fake.setCookies([]cdpCookie{
		{Name: "ttwid", Value: "v1", Domain: ".tiktok.com"},
		{Name: "sessionid", Value: "sess", Domain: ".tiktok.com"},
		{Name: "other", Value: "vx", Domain: ".example.com"},
	})
	poll = im.Status()
	if !poll.Active || !poll.LoggedIn || poll.Count != 2 {
		t.Fatalf("status (sessionid) = %+v, want active/logged-in/count=2", poll)
	}

	found := false
	for _, m := range fake.calledMethods() {
		if m == "Network.getAllCookies" {
			found = true
		}
	}
	if !found {
		t.Fatalf("CDP methods called = %v, want Network.getAllCookies", fake.calledMethods())
	}
}

func TestFinishBeforeLoginTearsDown(t *testing.T) {
	fake := startFakeCDP(t)
	launcher := &fakeLauncher{}
	im := newTestImporter(t, fake, launcher)
	fake.setCookies([]cdpCookie{
		{Name: "ttwid", Value: "v1", Domain: ".tiktok.com"},
	})
	mustStart(t, im)
	profile := profileFromArgs(t, launcher.lastArgs())
	if _, err := os.Stat(profile); err != nil {
		t.Fatalf("profile dir missing after Start: %v", err)
	}

	cookies, st, err := im.Finish()
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("Finish err = %v, want ErrNotLoggedIn", err)
	}
	if err.Error() != "Log in to TikTok in the helper window first" {
		t.Fatalf("Finish err = %q", err.Error())
	}
	if cookies != nil {
		t.Fatalf("Finish cookies = %v, want nil", cookies)
	}
	if st.Active || st.LoggedIn || st.Count != 1 {
		t.Fatalf("Finish status = %+v, want inactive/not-logged-in/count=1", st)
	}
	if !launcher.proc(0).wasKilled() || launcher.proc(0).termCalls() != 1 {
		t.Fatalf("proc terminate calls = %d, want 1 killed", launcher.proc(0).termCalls())
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists after Finish (stat err=%v)", err)
	}
	if im.Active() {
		t.Fatal("Active() = true after Finish")
	}
}

func TestFinishAfterLoginReturnsOnlyTikTokCookies(t *testing.T) {
	fake := startFakeCDP(t)
	launcher := &fakeLauncher{}
	im := newTestImporter(t, fake, launcher)
	fake.setCookies([]cdpCookie{
		{Name: "sessionid", Value: "sess", Domain: ".tiktok.com"},
		{Name: "ttwid", Value: "v1", Domain: "www.tiktok.com"},
		{Name: "google", Value: "no", Domain: ".google.com"},
		{Name: "empty", Value: "", Domain: ".tiktok.com"},
	})
	mustStart(t, im)
	profile := profileFromArgs(t, launcher.lastArgs())

	cookies, st, err := im.Finish()
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	want := map[string]any{"sessionid": "sess", "ttwid": "v1"}
	if len(cookies) != len(want) {
		t.Fatalf("cookies = %v, want %v", cookies, want)
	}
	for k, v := range want {
		if cookies[k] != v {
			t.Fatalf("cookies[%q] = %v, want %v", k, cookies[k], v)
		}
	}
	if st.LoggedIn != true || st.Count != 2 || st.Active {
		t.Fatalf("Finish status = %+v, want logged-in count=2 inactive", st)
	}
	if !launcher.proc(0).wasKilled() {
		t.Fatal("proc not terminated after Finish")
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists after Finish (stat err=%v)", err)
	}
}

func TestFinishNotOpen(t *testing.T) {
	im := New(t.TempDir())
	cookies, _, err := im.Finish()
	if !errors.Is(err, ErrNotOpen) {
		t.Fatalf("Finish err = %v, want ErrNotOpen", err)
	}
	if cookies != nil {
		t.Fatalf("cookies = %v, want nil", cookies)
	}
}

func TestCancelIdempotentAndSecondStart(t *testing.T) {
	fake := startFakeCDP(t)
	launcher := &fakeLauncher{}
	im := newTestImporter(t, fake, launcher)
	fake.setCookies([]cdpCookie{
		{Name: "sessionid", Value: "sess", Domain: ".tiktok.com"},
	})

	mustStart(t, im)
	profile1 := profileFromArgs(t, launcher.lastArgs())
	im.Cancel()
	im.Cancel()
	im.Stop()
	if launcher.proc(0).termCalls() != 1 {
		t.Fatalf("terminate calls after repeated Cancel = %d, want 1", launcher.proc(0).termCalls())
	}
	if _, err := os.Stat(profile1); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists after Cancel (stat err=%v)", err)
	}
	if im.Active() {
		t.Fatal("Active() = true after Cancel")
	}

	// Second Start after teardown works and can Finish.
	mustStart(t, im)
	if launcher.calls() != 2 {
		t.Fatalf("launcher calls = %d, want 2", launcher.calls())
	}
	cookies, _, err := im.Finish()
	if err != nil {
		t.Fatalf("second Finish: %v", err)
	}
	if cookies["sessionid"] != "sess" {
		t.Fatalf("cookies = %v, want sessionid=sess", cookies)
	}
	if !launcher.proc(1).wasKilled() {
		t.Fatal("second proc not terminated after Finish")
	}
	// Finish again on the closed importer: not-open error, no extra kill.
	if _, _, err := im.Finish(); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("repeat Finish err = %v, want ErrNotOpen", err)
	}
	if launcher.proc(1).termCalls() != 1 {
		t.Fatalf("second proc terminate calls = %d, want 1", launcher.proc(1).termCalls())
	}
}

func TestStartDebuggerTimeoutTearsDown(t *testing.T) {
	// Reserve then release a loopback port so nothing serves /json/list.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	launcher := &fakeLauncher{}
	im := New(t.TempDir())
	im.edgePath = `C:\fake\msedge.exe`
	im.launch = launcher.launch
	im.fixedPort = port
	im.targetTimeout = 300 * time.Millisecond
	im.targetPoll = 50 * time.Millisecond
	im.cdpTimeout = 500 * time.Millisecond
	defer im.Cancel()

	_, err = im.Start()
	if !errors.Is(err, ErrBrowserDidNotStart) {
		t.Fatalf("Start err = %v, want ErrBrowserDidNotStart", err)
	}
	if !launcher.proc(0).wasKilled() {
		t.Fatal("proc not terminated after debugger timeout")
	}
	profile := profileFromArgs(t, launcher.lastArgs())
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists after failed Start (stat err=%v)", err)
	}
	if im.Active() {
		t.Fatal("Active() = true after failed Start")
	}
}

func TestBrowserExitedStatusInactive(t *testing.T) {
	fake := startFakeCDP(t)
	launcher := &fakeLauncher{}
	im := newTestImporter(t, fake, launcher)
	fake.setCookies([]cdpCookie{
		{Name: "sessionid", Value: "sess", Domain: ".tiktok.com"},
	})
	mustStart(t, im)
	profile := profileFromArgs(t, launcher.lastArgs())

	launcher.proc(0).crash()
	st := im.Status()
	if st.Active {
		t.Fatalf("status after browser exit = %+v, want inactive", st)
	}
	if im.Active() {
		t.Fatal("Active() = true after browser exit")
	}
	// Finish mirrors the server's not-open branch and cleans up.
	if _, _, err := im.Finish(); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("Finish after exit err = %v, want ErrNotOpen", err)
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("profile dir still exists after Finish (stat err=%v)", err)
	}
}
