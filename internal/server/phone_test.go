package server

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

// phoneFixture is a desktop server plus the state it shares with the phone
// listener, which is bound to loopback so tests never open a LAN port.
func phoneFixture(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	t.Setenv("TLR_PHONE_ADDR", "127.0.0.1:0")
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	appState.SetFetchOverrideForTest(func(string, string, string) liveinfo.Info { return liveinfo.Info{} })
	srv := New(appState, fstest.MapFS{"phone.html": {Data: []byte("<html>phone</html>")}}, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.ClosePhone)
	return srv, ts
}

type phoneClient struct {
	t    *testing.T
	base string
	http *http.Client
}

func newPhoneClient(t *testing.T, base string) phoneClient {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return phoneClient{t: t, base: strings.TrimSuffix(base, "/"), http: &http.Client{Jar: jar}}
}

func (c phoneClient) do(method, path, body string, edit ...func(*http.Request)) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, fn := range edit {
		fn(req)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// enablePhone turns phone access on through the desktop API and returns the
// phone URL (without the code fragment) and the pairing code.
func enablePhone(t *testing.T, ts *httptest.Server) (string, string) {
	t.Helper()
	code, out, _ := call(t, ts, "POST", "/api/phone", `{"enabled":true}`)
	if code != 200 || out["enabled"] != true {
		t.Fatalf("enable: %d %v", code, out)
	}
	url, pin := out["url"].(string), out["code"].(string)
	base, fragment, _ := strings.Cut(url, "#")
	if len(pin) != 6 || fragment != pin {
		t.Fatalf("url %q does not carry code %q", url, pin)
	}
	if qr, _ := out["qr"].(string); !strings.HasPrefix(qr, "data:image/png;base64,") {
		t.Fatalf("qr = %.40q", out["qr"])
	}
	return base, pin
}

func wrongCode(pin string) string {
	if pin == "000000" {
		return "000001"
	}
	return "000000"
}

func TestPhoneAccessOffByDefaultAndPairs(t *testing.T) {
	srv, ts := phoneFixture(t)
	if code, out, _ := call(t, ts, "GET", "/api/phone", ""); code != 200 || out["enabled"] != false || out["code"] != nil {
		t.Fatalf("default: %d %v", code, out)
	}
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	if code, _ := phone.do("GET", "/api/creators", ""); code != 401 {
		t.Fatalf("unpaired creators: %d", code)
	}
	if code, _ := phone.do("POST", "/api/record", `{"username":"alice"}`); code != 401 {
		t.Fatalf("unpaired record: %d", code)
	}
	if code, out := phone.do("POST", "/pair", `{"code":"`+pin+`"}`); code != 200 {
		t.Fatalf("pair: %d %v", code, out)
	}

	srv.State.AddAccount("alice")
	code, out := phone.do("GET", "/api/creators", "")
	list, _ := out["creators"].([]any)
	if code != 200 || len(list) != 1 {
		t.Fatalf("creators: %d %v", code, out)
	}
	for key := range list[0].(map[string]any) {
		switch key {
		case "username", "nickname", "live", "recording", "job_status", "elapsed":
		default:
			t.Errorf("phone must not receive %q", key)
		}
	}

	// A disk reserve nothing can satisfy refuses the recording before any
	// network work, which is also the "could not start" path.
	srv.State.ApplySettings(map[string]any{"min_free_gb": 1e12})
	code, out = phone.do("POST", "/api/record", `{"username":"@Alice"}`)
	if code != 200 || out["started"] != false {
		t.Fatalf("record: %d %v", code, out)
	}
	if code, out := phone.do("POST", "/api/stop", `{"username":"alice"}`); code != 200 {
		t.Fatalf("stop: %d %v", code, out)
	}
	for _, path := range []string{"/api/record", "/api/stop"} {
		if code, _ := phone.do("POST", path, `{"username":"nobody"}`); code != 404 {
			t.Errorf("%s unknown creator: %d", path, code)
		}
	}
}

func TestPhoneListenerServesOnlyItsOwnRoutes(t *testing.T) {
	_, ts := phoneFixture(t)
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	phone.do("POST", "/pair", `{"code":"`+pin+`"}`)
	if code, _ := phone.do("GET", "/", ""); code != 200 {
		t.Fatalf("page: %d", code)
	}
	for _, path := range []string{"/api/settings", "/api/bootstrap", "/api/accounts", "/api/phone", "/api/cookie-profiles", "/index.html", "/app.js"} {
		if code, _ := phone.do("GET", path, ""); code != 404 {
			t.Errorf("GET %s on the phone listener = %d, want 404", path, code)
		}
	}
	if code, _ := phone.do("POST", "/api/stop-all", `{}`); code != 404 {
		t.Errorf("stop-all = %d, want 404", code)
	}
}

func TestPhoneRejectsForeignRequests(t *testing.T) {
	srv, ts := phoneFixture(t)
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	phone.do("POST", "/pair", `{"code":"`+pin+`"}`)

	// DNS rebinding: a hostname, even one resolving to this PC.
	if code, _ := phone.do("GET", "/api/creators", "", func(r *http.Request) { r.Host = "evil.example:80" }); code != 403 {
		t.Errorf("hostname Host = %d, want 403", code)
	}
	if code, _ := phone.do("POST", "/api/stop", `{"username":"a"}`, func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); code != 403 {
		t.Errorf("foreign origin = %d, want 403", code)
	}
	if code, _ := phone.do("POST", "/api/stop", `{"username":"a"}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }); code != 415 {
		t.Errorf("non-JSON post = %d, want 415", code)
	}

	// A public peer (a forwarded router port) never gets in.
	from := func(peer string) int {
		req := httptest.NewRequest("GET", "http://192.168.1.2:47800/", nil)
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{Port: 47800}))
		req.RemoteAddr = peer
		rec := httptest.NewRecorder()
		srv.phoneHandler(rec, req)
		return rec.Code
	}
	if lan, public := from("192.168.1.9:5555"), from("8.8.8.8:5555"); lan != 200 || public != 403 {
		t.Errorf("peers: LAN = %d, public = %d", lan, public)
	}
}

func TestPhonePairingLocksAfterFiveWrongCodes(t *testing.T) {
	_, ts := phoneFixture(t)
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	for i := 0; i < phonePairTries; i++ {
		if code, _ := phone.do("POST", "/pair", `{"code":"`+wrongCode(pin)+`"}`); code != 401 {
			t.Fatalf("wrong code %d: %d", i, code)
		}
	}
	if code, _ := phone.do("POST", "/pair", `{"code":"`+pin+`"}`); code != 429 {
		t.Fatalf("locked pairing accepted the code: %d", code)
	}
	if _, out, _ := call(t, ts, "GET", "/api/phone", ""); out["locked"] != true {
		t.Errorf("desktop not told pairing is locked: %v", out)
	}
}

func TestPhonePairingSurvivesRestartAndDisableRevokes(t *testing.T) {
	srv, ts := phoneFixture(t)
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	phone.do("POST", "/pair", `{"code":"`+pin+`"}`)

	// Restart: the listener comes back by itself and the phone stays paired.
	srv.ClosePhone()
	again := New(srv.State, srv.WebFS, false, t.TempDir())
	t.Cleanup(again.ClosePhone)
	again.StartPhoneAccess()
	ts2 := httptest.NewServer(again.Handler())
	defer ts2.Close()
	_, out, _ := call(t, ts2, "GET", "/api/phone", "")
	if out["enabled"] != true {
		t.Fatalf("not restored: %v", out)
	}
	newBase, _, _ := strings.Cut(out["url"].(string), "#")
	phone.base = strings.TrimSuffix(newBase, "/") // cookies ignore the port
	if code, _ := phone.do("GET", "/api/creators", ""); code != 200 {
		t.Fatalf("paired phone after restart: %d", code)
	}

	if code, out, _ := call(t, ts2, "POST", "/api/phone", `{"enabled":false}`); code != 200 || out["enabled"] != false {
		t.Fatalf("disable: %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(srv.State.DataDir(), phoneTokenFile)); !os.IsNotExist(err) {
		t.Errorf("token file left behind: %v", err)
	}
	if _, err := phone.http.Get(phone.base + "/"); err == nil {
		t.Error("listener still answering after disable")
	}
	newBase, _ = enablePhone(t, ts2)
	phone.base = strings.TrimSuffix(newBase, "/")
	if code, _ := phone.do("GET", "/api/creators", ""); code != 401 {
		t.Errorf("old pairing accepted after disable: %d", code)
	}
}

func TestPhoneRecordReportsAStartedJob(t *testing.T) {
	srv, ts := phoneFixture(t)
	// A proxy that never answers keeps the job running and sends nothing out.
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-first: drop the connection, then wait for the job.
	t.Cleanup(srv.State.Shutdown)
	t.Cleanup(func() { proxy.Close() })
	srv.State.ApplySettings(map[string]any{
		"proxy": "http://" + proxy.Addr().String(), "use_tikrec": false, "min_free_gb": 0, "request_timeout_s": 1,
	})
	srv.State.AddAccount("alice")
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	phone.do("POST", "/pair", `{"code":"`+pin+`"}`)
	if code, out := phone.do("POST", "/api/record", `{"username":"alice"}`); code != 200 || out["started"] != true {
		t.Fatalf("record: %d %v", code, out)
	}
	if code, _ := phone.do("POST", "/api/stop", `{"username":"alice"}`); code != 200 {
		t.Fatalf("stop: %d", code)
	}
}

func TestPhoneSwitchStaysOnWhenThePortIsTaken(t *testing.T) {
	srv, ts := phoneFixture(t)
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	t.Setenv("TLR_PHONE_ADDR", busy.Addr().String())
	if code, _, _ := call(t, ts, "POST", "/api/phone", `{"enabled":true}`); code != 500 {
		t.Fatalf("enable on a taken port: %d", code)
	}
	if err := os.WriteFile(srv.phoneTokenPath(), []byte("paired-before"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.StartPhoneAccess()
	if _, out, _ := call(t, ts, "GET", "/api/phone", ""); out["enabled"] != true || out["error"] == nil {
		t.Fatalf("status: %v", out)
	}
	if _, out, _ := call(t, ts, "POST", "/api/phone", `{"enabled":false}`); out["enabled"] != false {
		t.Fatalf("disable: %v", out)
	}
}
