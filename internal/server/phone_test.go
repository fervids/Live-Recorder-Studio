package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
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
	srv := New(appState, fstest.MapFS{
		"phone.html": {Data: []byte("pairing page")}, "index.html": {Data: []byte("studio")},
		"app.js": {Data: []byte("app")}, "mobile.css": {Data: []byte("css")},
	}, false, t.TempDir())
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

// pairedPhone turns access on and returns a client that has paired.
func pairedPhone(t *testing.T, ts *httptest.Server) phoneClient {
	t.Helper()
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	if code, out := phone.do("POST", "/pair", `{"code":"`+pin+`"}`); code != 200 {
		t.Fatalf("pair: %d %v", code, out)
	}
	return phone
}

func (c phoneClient) page(path string) (int, string) {
	c.t.Helper()
	resp, err := c.http.Get(c.base + path)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestPhoneAccessOffByDefaultAndPairs(t *testing.T) {
	_, ts := phoneFixture(t)
	if code, out, _ := call(t, ts, "GET", "/api/phone", ""); code != 200 || out["enabled"] != false || out["code"] != nil {
		t.Fatalf("default: %d %v", code, out)
	}
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	if code, body := phone.page("/"); code != 200 || body != "pairing page" {
		t.Fatalf("unpaired home: %d %q", code, body)
	}
	for _, path := range []string{"/app.js", "/api/bootstrap", "/api/accounts", "/api/events"} {
		if code, _ := phone.do("GET", path, ""); code != 401 {
			t.Errorf("unpaired GET %s = %d, want 401", path, code)
		}
	}
	if code, _ := phone.do("POST", "/api/stop-all", ""); code != 401 {
		t.Fatalf("unpaired stop-all: %d", code)
	}
	if code, out := phone.do("POST", "/pair", `{"code":"`+pin+`"}`); code != 200 {
		t.Fatalf("pair: %d %v", code, out)
	}
	if code, body := phone.page("/"); code != 200 || body != "studio" {
		t.Fatalf("paired home should be the desktop interface: %d %q", code, body)
	}
}

func TestPhoneUsesTheDesktopAPI(t *testing.T) {
	srv, ts := phoneFixture(t)
	srv.SetWhatsNew(map[string]any{"version": "x"})
	phone := pairedPhone(t, ts)

	code, boot := phone.do("GET", "/api/bootstrap", "")
	if code != 200 || boot["remote"] != true || boot["whats_new"] != nil {
		t.Fatalf("bootstrap: %d remote=%v whats_new=%v", code, boot["remote"], boot["whats_new"])
	}
	if _, desk, _ := call(t, ts, "GET", "/api/bootstrap", ""); desk["remote"] != false || desk["whats_new"] == nil {
		t.Fatalf("the phone must not use up the PC's what's-new: %v", desk["whats_new"])
	}
	// Account management runs through the same handlers as the desktop.
	if code, out := phone.do("POST", "/api/accounts", `{"username":"alice"}`); code >= 300 {
		t.Fatalf("add: %d %v", code, out)
	}
	if code, out := phone.do("PATCH", "/api/accounts/alice", `{"auto_record":true,"notes":"n"}`); code != 200 {
		t.Fatalf("patch: %d %v", code, out)
	}
	if acc := srv.State.PublicAccount("alice"); acc["auto_record"] != true || acc["notes"] != "n" {
		t.Fatalf("patch not applied: %v", acc)
	}
	// A disk reserve nothing can satisfy refuses the recording before any network work.
	srv.State.ApplySettings(map[string]any{"min_free_gb": 1e12})
	for _, path := range []string{"/api/accounts/alice/record", "/api/accounts/alice/stop", "/api/stop-all"} {
		if code, out := phone.do("POST", path, ""); code != 200 {
			t.Errorf("POST %s = %d %v", path, code, out)
		}
	}
	if code, out := phone.do("DELETE", "/api/accounts/alice", ""); code != 200 || srv.State.PublicAccount("alice") != nil {
		t.Fatalf("delete: %d %v", code, out)
	}
	for _, path := range []string{"/api/recordings", "/api/stats", "/api/logs", "/api/cookie-profiles", "/mobile.css"} {
		if code, _ := phone.page(path); code != 200 {
			t.Errorf("GET %s = %d", path, code)
		}
	}
}

func TestPhoneRouteAllowlist(t *testing.T) {
	_, ts := phoneFixture(t)
	phone := pairedPhone(t, ts)
	for _, route := range []string{
		"GET /api/phone", "POST /api/phone", "POST /api/pick-folder", "POST /api/ui/show",
		"POST /api/cookie-profiles/0/reveal", "GET /api/cookie-profiles/0", "GET /phone.html",
		"POST /api/accounts/a/other", "DELETE /api/settings", "GET /api/anything-new",
	} {
		method, path, _ := strings.Cut(route, " ")
		if code, out := phone.do(method, path, ""); code != 404 || out["error"] != "Do this on your PC." {
			t.Errorf("%s = %d %v, want refused", route, code, out)
		}
	}
	for _, route := range []string{
		"GET /vendor/hls.js", "HEAD /api/recordings/file", "GET /api/preview/a", "GET /stream/a",
		"GET /hls/a/playlist.m3u8", "POST /api/accounts/a/check-cookies", "DELETE /api/cookie-profiles/2",
		"PATCH /api/cookie-profiles/2", "POST /api/video/trim", "POST /api/recordings/delete",
		"POST /api/update/install", "GET /api/recordings/chat",
	} {
		method, path, _ := strings.Cut(route, " ")
		if !phoneRouteAllowed(method, path) {
			t.Errorf("%s should be open to a paired phone", route)
		}
	}
}

// Every route the interface calls is either open to phones or deliberately not.
func TestPhoneAllowlistCoversTheInterface(t *testing.T) {
	app, err := os.ReadFile(filepath.Join("..", "..", "web", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	pcOnly := map[string]bool{"/api/phone": true, "/api/pick-folder": true}
	seen := 0
	for _, m := range regexp.MustCompile("api\\(\\s*[\"`](/api/[a-z0-9/-]+)[\"`?]").FindAllStringSubmatch(string(app), -1) {
		path, ok := m[1], false
		for _, method := range []string{"GET", "POST", "PUT"} {
			ok = ok || phoneRouteAllowed(method, path)
		}
		seen++
		if !ok && !pcOnly[path] {
			t.Errorf("app.js calls %s, which phones cannot reach: list it in phoneRoutes or pcOnly", path)
		}
	}
	if seen < 40 {
		t.Fatalf("only found %d calls; the pattern needs updating", seen)
	}
}

func TestPhoneNeverSeesSavedSecrets(t *testing.T) {
	srv, ts := phoneFixture(t)
	const proxy, hook = "http://user:pw@10.0.0.1:8", "https://discord.com/api/webhooks/1/secret"
	srv.State.ApplySettings(map[string]any{"proxy": proxy, "webhook_url": hook, "euler_api_key": "k-secret"})
	phone := pairedPhone(t, ts)
	for _, path := range []string{"/api/bootstrap", "/api/settings"} {
		_, body := phone.page(path)
		for _, secret := range []string{"user:pw", "webhooks/1/secret", "k-secret"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaks %q", path, secret)
			}
		}
	}
	// A save from the phone echoes the hidden values and must not overwrite them.
	ffmpeg := srv.State.SettingString("ffmpeg_path")
	code, out := phone.do("PUT", "/api/settings", `{"proxy":"`+hiddenValue+`","webhook_url":"`+hiddenValue+
		`","ffmpeg_path":"powershell","telemetry_endpoint":"http://evil.example","poll_interval":120}`)
	if code != 200 {
		t.Fatalf("save: %d %v", code, out)
	}
	if out["settings"].(map[string]any)["proxy"] != hiddenValue {
		t.Errorf("the save's reply leaks the proxy: %v", out["settings"])
	}
	if srv.State.SettingString("proxy") != proxy || srv.State.SettingString("webhook_url") != hook {
		t.Errorf("hidden values overwrote the saved ones: %q", srv.State.SettingString("proxy"))
	}
	if srv.State.SettingString("ffmpeg_path") != ffmpeg || srv.State.SettingString("telemetry_endpoint") == "http://evil.example" {
		t.Error("a phone changed a PC-only setting")
	}
	if fmt.Sprint(srv.State.Setting("poll_interval")) != "120" {
		t.Errorf("ordinary setting not saved: %v", srv.State.Setting("poll_interval"))
	}
	// New values and clearing still work from the phone.
	if code, out := phone.do("PUT", "/api/settings", `{"proxy":""}`); code != 200 || srv.State.SettingString("proxy") != "" {
		t.Errorf("clear: %d %v", code, out)
	}
	for _, dir := range []string{`\\evil\share\x`, `//evil/share/x`} {
		if code, out := phone.do("PUT", "/api/settings", `{"output_dir":"`+dir+`"}`); code != 400 {
			t.Errorf("network folder %s = %d %v", dir, code, out)
		}
	}
	// The PC still sees the real values.
	if _, desk, _ := call(t, ts, "GET", "/api/settings", ""); desk["settings"].(map[string]any)["euler_api_key"] != "k-secret" {
		t.Error("desktop settings were masked")
	}
}

func TestPhonePreviewStaysOnThePhoneOrigin(t *testing.T) {
	srv, ts := phoneFixture(t)
	srv.SetPreviewOrigins(ts.URL, []string{"http://127.0.0.1:1"})
	srv.State.AddAccount("alice")
	srv.State.SetStreamsForTest("alice", []tiktok.Stream{{Label: "HD", URL: "https://cdn.example/a.flv", Format: "flv"}})
	phone := pairedPhone(t, ts)
	if code, out := phone.do("GET", "/api/preview/alice", ""); code != 200 || out["url"] != "/stream/alice?q=0" {
		t.Fatalf("phone preview: %d %v", code, out)
	}
	if _, out, _ := call(t, ts, "GET", "/api/preview/alice", ""); out["url"] != "http://127.0.0.1:1/stream/alice?q=0" {
		t.Fatalf("desktop preview changed: %v", out)
	}
	if code, out := phone.do("GET", "/stream/nobody", ""); code != 404 || out["error"] != "Unknown account" {
		t.Fatalf("phone stream route: %d %v", code, out)
	}
}

func TestPhoneRejectsForeignRequests(t *testing.T) {
	srv, ts := phoneFixture(t)
	base, pin := enablePhone(t, ts)
	phone := newPhoneClient(t, base)
	phone.do("POST", "/pair", `{"code":"`+pin+`"}`)

	// DNS rebinding: a hostname, even one resolving to this PC.
	if code, _ := phone.do("GET", "/api/accounts", "", func(r *http.Request) { r.Host = "evil.example:80" }); code != 403 {
		t.Errorf("hostname Host = %d, want 403", code)
	}
	if code, _ := phone.do("POST", "/api/stop-all", `{}`, func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); code != 403 {
		t.Errorf("foreign origin = %d, want 403", code)
	}
	if code, _ := phone.do("POST", "/api/stop-all", `{}`, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }); code != 415 {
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
	if code, _ := phone.do("GET", "/api/accounts", ""); code != 200 {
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
	if code, _ := phone.do("GET", "/api/accounts", ""); code != 401 {
		t.Errorf("old pairing accepted after disable: %d", code)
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
