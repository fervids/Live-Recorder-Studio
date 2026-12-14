package server

// Phase 5 ports from tests/test_hunt_server.py + test_hunt_server2.py
// (auto_record coercion, patch/reorder validation), test_audit_regressions.py
// (cookie secret exposure, webhook guard, malformed JSON, cross-origin),
// tests/test_phase2_server_fixes.py (host/content-length/body plumbing,
// video output path safety, log scrubbing) and tests/test_fix_webapp.py
// (settings abort-atomicity, stats export header injection).
//
// Python's cookie-import finish cases (test_hunt_server*) need a fake
// helper-browser seam: the Go Server holds a concrete *cookiehelper.Importer
// with no injection point, so the zero-based-index behaviour is pinned at
// the state layer instead (state phase5 tests).

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

// --- hunt_server2: PATCH auto_record coercion --------------------------------

func TestPhase5PatchAutoRecordCoercionTable(t *testing.T) {
	ts := newTestServer(t)
	code, out, _ := call(t, ts, "POST", "/api/accounts", `{"username":"huntAutoRecord2"}`)
	if code != 200 {
		t.Fatalf("add account = %d %v", code, out)
	}
	cases := []struct {
		payload string
		want    bool
	}{
		{`"false"`, false},
		{`"true"`, true},
		{`true`, true},
		{`false`, false},
		{`"yes"`, true},
		{`"on"`, true},
		{`"1"`, true},
		{`"no"`, false},
		{`"off"`, false},
		{`"0"`, false},
	}
	for _, tc := range cases {
		code, out, _ := call(t, ts, "PATCH", "/api/accounts/huntAutoRecord2",
			fmt.Sprintf(`{"auto_record":%s}`, tc.payload))
		if code != 200 {
			t.Fatalf("PATCH auto_record=%s = %d %v", tc.payload, code, out)
		}
		acc, _ := out["account"].(map[string]any)
		if acc["auto_record"] != tc.want {
			t.Errorf("PATCH auto_record=%s -> %v, want %v (bool(\"false\") trap)", tc.payload, acc["auto_record"], tc.want)
		}
	}
}

func TestPhase5PatchEmptyNameAndExistingUpdate(t *testing.T) {
	ts := newTestServer(t)
	code, _, _ := call(t, ts, "PATCH", "/api/accounts/", `{"notes":"x"}`)
	if code != 404 {
		t.Errorf("PATCH empty name = %d, want 404", code)
	}
	code, out, _ := call(t, ts, "POST", "/api/accounts", `{"username":"patchMe"}`)
	if code != 200 {
		t.Fatalf("add = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "PATCH", "/api/accounts/patchMe", `{"notes":"hello"}`)
	acc, _ := out["account"].(map[string]any)
	if code != 200 || acc["notes"] != "hello" {
		t.Errorf("PATCH existing = %d %v, want 200 with notes=hello", code, out)
	}
}

func TestPhase5ReorderValidation(t *testing.T) {
	ts := newTestServer(t)
	for _, name := range []string{"beta", "alpha", "gamma"} {
		code, out, _ := call(t, ts, "POST", "/api/accounts", fmt.Sprintf(`{"username":%q}`, name))
		if code != 200 {
			t.Fatalf("add %s = %d %v", name, code, out)
		}
	}
	for _, body := range []string{
		`{"order":"nope"}`,
		`{"order":["alpha",42]}`,
		`{"order":[null]}`,
		`{"order":[["alpha"]]}`,
		`{}`,
	} {
		code, out, _ := call(t, ts, "POST", "/api/accounts/reorder", body)
		if code != 400 || out["error"] != "order must be a list of usernames" {
			t.Errorf("reorder %s = %d %v, want 400 list-of-usernames", body, code, out)
		}
	}
	code, out, _ := call(t, ts, "POST", "/api/accounts/reorder", `{"order":["gamma","alpha"]}`)
	if code != 200 {
		t.Fatalf("valid reorder = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/accounts", "")
	if code != 200 {
		t.Fatalf("list = %d", code)
	}
	accts, _ := out["accounts"].([]any)
	names := []string{}
	for _, a := range accts {
		m, _ := a.(map[string]any)
		names = append(names, fmt.Sprint(m["username"]))
	}
	want := []string{"gamma", "alpha", "beta"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v (requested first, rest preserved)", names, want)
	}
}

// --- audit: cookie secret exposure --------------------------------------------

func phase5RawGet(t *testing.T, ts *httptest.Server, path, origin string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest("GET", ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(data)
}

func phase5SeedSecretProfile(t *testing.T, ts *httptest.Server) {
	t.Helper()
	code, out, _ := call(t, ts, "POST", "/api/cookie-profiles",
		`{"name":"audit-profile","cookies":{"sessionid":"SESSION-SECRET","msToken":"TOKEN-SECRET"}}`)
	if code != 200 {
		t.Fatalf("seed profile = %d %v", code, out)
	}
}

func TestPhase5CookieDetailHidesSecrets(t *testing.T) {
	ts := newTestServer(t)
	phase5SeedSecretProfile(t, ts)
	code, headers, body := phase5RawGet(t, ts, "/api/cookie-profiles/0", "https://evil.example")
	if code != 200 {
		t.Fatalf("detail = %d %s", code, body)
	}
	for _, secret := range []string{"SESSION-SECRET", "TOKEN-SECRET", "sessionid", "msToken", `"cookies"`, `"keys"`, "device_id"} {
		if strings.Contains(body, secret) {
			t.Errorf("detail body leaks %q: %s", secret, body)
		}
	}
	if headers.Get("Access-Control-Allow-Origin") != "" {
		t.Error("cross-origin detail response carries Access-Control-Allow-Origin")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatal(err)
	}
	profile, _ := decoded["profile"].(map[string]any)
	wantKeys := map[string]bool{"index": true, "name": true, "source": true, "has_session": true, "accounts": true}
	if len(profile) != len(wantKeys) {
		t.Fatalf("detail profile keys = %v, want exactly index/name/source/has_session/accounts", profile)
	}
	for k := range wantKeys {
		if _, ok := profile[k]; !ok {
			t.Errorf("detail profile missing %q", k)
		}
	}
	if profile["has_session"] != true || profile["name"] != "audit-profile" {
		t.Errorf("detail profile = %v, want has_session=true name=audit-profile", profile)
	}
}

func TestPhase5CookieListKeyCountNoSecrets(t *testing.T) {
	ts := newTestServer(t)
	phase5SeedSecretProfile(t, ts)
	code, _, body := phase5RawGet(t, ts, "/api/cookie-profiles", "")
	if code != 200 {
		t.Fatalf("list = %d %s", code, body)
	}
	for _, secret := range []string{"SESSION-SECRET", "TOKEN-SECRET", "sessionid", "msToken", `"keys"`} {
		if strings.Contains(body, secret) {
			t.Errorf("list body leaks %q: %s", secret, body)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatal(err)
	}
	profiles, _ := decoded["profiles"].([]any)
	if len(profiles) != 1 {
		t.Fatalf("profiles = %v, want 1", decoded)
	}
	p0, _ := profiles[0].(map[string]any)
	if p0["key_count"] != float64(2) {
		t.Errorf("key_count = %v, want 2 (count only, never names)", p0["key_count"])
	}
	if _, present := p0["keys"]; present {
		t.Error("list profile carries a keys field (SEC-1 regression: UI reads keys.length)")
	}
}

func TestPhase5RevealSpoofedHostRejected(t *testing.T) {
	ts := newTestServer(t)
	phase5SeedSecretProfile(t, ts)
	hostPort := strings.TrimPrefix(ts.URL, "http://")
	req, err := http.NewRequest("POST", ts.URL+"/api/cookie-profiles/0/reveal", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "evil@" + hostPort
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("spoofed-host reveal = %d, want 400 before any secret read", resp.StatusCode)
	}
	if strings.Contains(string(data), "SESSION-SECRET") {
		t.Errorf("spoofed-host reveal leaked the secret: %s", data)
	}
}

func TestPhase5CrossOriginSSEAndStreamNoACAO(t *testing.T) {
	ts := newTestServer(t)
	// SSE with a foreign Origin: no ACAO header.
	req, _ := http.NewRequest("GET", ts.URL+"/api/events", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("SSE response carries Access-Control-Allow-Origin for a foreign origin")
	}
	resp.Body.Close()
	// Unknown stream account with a foreign Origin: 404, still no ACAO.
	_, headers, _ := phase5RawGet(t, ts, "/stream/does-not-exist", "https://evil.example")
	if headers.Get("Access-Control-Allow-Origin") != "" {
		t.Error("stream 404 carries Access-Control-Allow-Origin for a foreign origin")
	}
}

func TestPhase5MalformedJSONClean400(t *testing.T) {
	ts := newTestServer(t)
	req, _ := http.NewRequest("POST", ts.URL+"/api/accounts/quick-add", strings.NewReader("{oops"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("malformed JSON mutation = %d %s, want clean 400", resp.StatusCode, data)
	}
	if !strings.Contains(string(data), "Malformed JSON") {
		t.Errorf("body = %s, want a Malformed JSON error", data)
	}
	if strings.Contains(string(data), "Traceback") {
		t.Errorf("body leaked a traceback: %s", data)
	}
}

func TestPhase5WebhookPrivateURLsRejected(t *testing.T) {
	ts := newTestServer(t)
	for _, u := range []string{
		"https://192.168.1.10/hook",
		"http://127.0.0.1:9999/hook",
		"https://user:password@hooks.example/hook",
	} {
		code, out, _ := call(t, ts, "PUT", "/api/settings", fmt.Sprintf(`{"webhook_url":%q}`, u))
		if code != 400 {
			t.Errorf("webhook %q = %d %v, want 400", u, code, out)
		} else if !strings.Contains(strings.ToLower(fmt.Sprint(out["error"])), "webhook") {
			t.Errorf("webhook %q error = %v, want it to mention webhook", u, out["error"])
		}
	}
}

// --- fix_webapp: settings abort + stats export ---------------------------------

func TestPhase5SettingsBadValueAbortsEveryUpdate(t *testing.T) {
	ts := newTestServer(t)
	code, _, _ := call(t, ts, "PUT", "/api/settings", `{"theme":"light"}`)
	if code != 200 {
		t.Fatalf("set light = %d", code)
	}
	code, out, _ := call(t, ts, "PUT", "/api/settings", `{"theme":"dark","encoder":"bogus"}`)
	if code != 400 {
		t.Fatalf("bad encoder PUT = %d %v, want 400", code, out)
	}
	_, boot, _ := call(t, ts, "GET", "/api/bootstrap", "")
	settings, _ := boot["settings"].(map[string]any)
	if settings["theme"] != "light" {
		t.Errorf("theme = %v after rejected PUT, want light (bad value aborts every other update)", settings["theme"])
	}
}

func TestPhase5StatsExportCannotInjectHeaders(t *testing.T) {
	ts := newTestServer(t)
	resp, err := ts.Client().Get(ts.URL + "/api/stats/export?kind=" + "summary%0d%0aInjected:%20pwned")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("export = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Injected") != "" {
		t.Errorf("injected response header present: %q", resp.Header.Get("Injected"))
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "stats-summary.csv") {
		t.Errorf("Content-Disposition = %q, want the whitelisted summary kind", cd)
	}
}

// --- phase2: host / content-length / body plumbing (raw sockets) ----------------

func phase5Addr(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	return strings.TrimPrefix(ts.URL, "http://")
}

func phase5RawStatus(t *testing.T, addr, payload string) int {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	statusLine, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil && statusLine == "" {
		t.Fatalf("reading status line: %v", err)
	}
	fields := strings.Fields(statusLine)
	if len(fields) < 2 {
		t.Fatalf("bad status line %q", statusLine)
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("bad status line %q", statusLine)
	}
	return code
}

func TestPhase5HostValidationRaw(t *testing.T) {
	ts := newTestServer(t)
	addr := phase5Addr(t, ts)
	cases := []struct {
		name    string
		payload string
		want    []int
	}{
		{"1.1 missing host", "GET /api/health HTTP/1.1\r\nConnection: close\r\n\r\n", []int{400}},
		{"1.1 at-sign host", "GET /api/health HTTP/1.1\r\nHost: evil@" + addr + "\r\nConnection: close\r\n\r\n", []int{400, 403}},
		{"1.1 wrong port host", "GET /api/health HTTP/1.1\r\nHost: 127.0.0.1:1\r\nConnection: close\r\n\r\n", []int{403}},
		{"1.1 foreign host", "GET /api/health HTTP/1.1\r\nHost: evil.example\r\nConnection: close\r\n\r\n", []int{400, 403}},
		{"1.1 good host", "GET /api/health HTTP/1.1\r\nHost: " + addr + "\r\nConnection: close\r\n\r\n", []int{200}},
		{"1.0 missing host allowed", "GET /api/health HTTP/1.0\r\nConnection: close\r\n\r\n", []int{200}},
		{"1.0 good host", "GET /api/health HTTP/1.0\r\nHost: " + addr + "\r\nConnection: close\r\n\r\n", []int{200}},
		{"1.0 at-sign host", "GET /api/health HTTP/1.0\r\nHost: evil@" + addr + "\r\nConnection: close\r\n\r\n", []int{400, 403}},
		{"1.0 foreign host", "GET /api/health HTTP/1.0\r\nHost: evil.example\r\nConnection: close\r\n\r\n", []int{400, 403}},
	}
	for _, tc := range cases {
		got := phase5RawStatus(t, addr, tc.payload)
		ok := false
		for _, want := range tc.want {
			if got == want {
				ok = true
			}
		}
		if !ok {
			t.Errorf("%s: status = %d, want one of %v", tc.name, got, tc.want)
		}
	}
}

func phase5PostHEAD(addr string, headers, body string) string {
	return "POST /api/stop-all HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\n" + headers + "Connection: close\r\n\r\n" + body
}

func TestPhase5ContentLengthRaw(t *testing.T) {
	ts := newTestServer(t)
	addr := phase5Addr(t, ts)

	// Missing Content-Length is an empty body; zero is valid.
	if got := phase5RawStatus(t, addr, phase5PostHEAD(addr, "", "")); got != 200 {
		t.Errorf("missing CL = %d, want 200 (empty body)", got)
	}
	if got := phase5RawStatus(t, addr, phase5PostHEAD(addr, "Content-Length: 0\r\n", "")); got != 200 {
		t.Errorf("CL 0 = %d, want 200", got)
	}
	// Chunked transfer encoding is refused with 411 by the guard.
	if got := phase5RawStatus(t, addr, phase5PostHEAD(addr, "Transfer-Encoding: chunked\r\n", "0\r\n\r\n")); got != 411 {
		t.Errorf("chunked = %d, want 411", got)
	}
	// Non-digit / malformed lengths are rejected (Go's parser: 400; the
	// app guard mirrors Python's 400/413 split where reachable).
	for _, v := range []string{"1_0", "+1", "-1", "junk", "1.0", "1x"} {
		got := phase5RawStatus(t, addr, phase5PostHEAD(addr, "Content-Length: "+v+"\r\n", ""))
		if got != 400 && got != 413 {
			t.Errorf("CL %q = %d, want 400 or 413", v, got)
		}
	}
	// Oversized declared length: guard answers 413 without reading a body.
	oversized := strconv.Itoa(1024*1024 + 1)
	if got := phase5RawStatus(t, addr, phase5PostHEAD(addr, "Content-Length: "+oversized+"\r\n", "")); got != 413 {
		t.Errorf("oversized CL = %d, want 413", got)
	}
}

func TestPhase5PersistentConnectionEmptyThenBodyPost(t *testing.T) {
	// test_two_different_posts_on_one_persistent_connection /
	// test_empty_post_then_body_post_on_one_persistent_connection
	ts := newTestServer(t)
	addr := phase5Addr(t, ts)
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	reader := bufio.NewReader(conn)
	readResponse := func() (int, string) {
		statusLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("status line: %v (%q)", err, statusLine)
		}
		code := 0
		_, _ = fmt.Sscan(strings.Fields(statusLine)[1], &code)
		contentLength := 0
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\r\n" {
				break
			}
			if strings.HasPrefix(strings.ToLower(line), "content-length:") {
				_, _ = fmt.Sscan(strings.TrimSpace(strings.TrimPrefix(strings.ToLower(line), "content-length:")), &contentLength)
			}
		}
		body := make([]byte, contentLength)
		if _, err := io.ReadFull(reader, body); err != nil {
			t.Fatal(err)
		}
		return code, string(body)
	}

	emptyReq := "POST /api/stop-all HTTP/1.1\r\nHost: " + addr + "\r\nContent-Type: application/json\r\nContent-Length: 0\r\n\r\n"
	if _, err := io.WriteString(conn, emptyReq); err != nil {
		t.Fatal(err)
	}
	if code, _ := readResponse(); code != 200 {
		t.Fatalf("empty POST = %d, want 200", code)
	}

	body := `{"username":"afterEmpty"}`
	bodyReq := fmt.Sprintf("POST /api/accounts HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		addr, len(body), body)
	if _, err := io.WriteString(conn, bodyReq); err != nil {
		t.Fatal(err)
	}
	code, respBody := readResponse()
	if code != 200 {
		t.Fatalf("body POST on same connection = %d %s, want 200 (empty post must not poison the connection)", code, respBody)
	}
	if !strings.Contains(respBody, "afterEmpty") {
		t.Errorf("second response = %s, want the created account", respBody)
	}
}

// test_body_rejects_non_standard_and_recursive_non_finite_json +
// test_body_requires_object_and_json_decode_error_is_400 +
// test_guard_and_body_share_one_cached_body_within_request
func TestPhase5BodyObjectRejects(t *testing.T) {
	rejected := []string{
		"NaN", "Infinity", "-Infinity",
		`{"x": NaN}`, `{"x": Infinity}`, `{"x": -Infinity}`,
		`{"x": [1, {"y": NaN}]}`, `{"x": [1, {"y": Infinity}]}`,
		`{"x": 1e999}`, `{"x": [1e999]}`, `{"x": {"y": 1e999}}`,
		"{oops",
	}
	for _, raw := range rejected {
		ctx := &reqCtx{body: []byte(raw)}
		if _, rerr := ctx.bodyObject(); rerr == nil || rerr.code != 400 {
			t.Errorf("bodyObject(%q) err = %v, want 400", raw, rerr)
		}
	}
	ctx := &reqCtx{body: []byte(`{"x": [1, {"y": 1.25}]}`)}
	got, rerr := ctx.bodyObject()
	if rerr != nil {
		t.Fatalf("valid nested body rejected: %v", rerr)
	}
	if x, _ := got["x"].([]any); len(x) != 2 {
		t.Errorf("decoded x = %v, want [1 {y:1.25}]", got["x"])
	}
	// Same cached body serves repeated parses within one request.
	again, _ := ctx.bodyObject()
	if fmt.Sprint(again["x"]) != fmt.Sprint(got["x"]) {
		t.Errorf("second bodyObject = %v, want the same cached parse %v", again, got)
	}

	arr := &reqCtx{body: []byte("[1]")}
	if _, rerr := arr.bodyObject(); rerr == nil || rerr.code != 400 || !strings.Contains(rerr.message, "object") {
		t.Errorf("array body err = %v, want 400 mentioning object", rerr)
	}
}

// --- phase2: video output path safety -------------------------------------------

func TestPhase5VideoOutputPathSafety(t *testing.T) {
	folder := t.TempDir()
	writephase5 := func(name, content string) {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writephase5("clip.mp4", "one")
	writephase5("clip-2.mp4", "two")
	path, name, rerr := videoOutputPath(folder, "clip.mp4")
	if rerr != nil {
		t.Fatalf("videoOutputPath collision numbering: %v", rerr)
	}
	if name != "clip-3.mp4" || path != filepath.Join(folder, "clip-3.mp4") {
		t.Errorf("collision = (%q,%q), want clip-3.mp4 (lexists, not collision-numbered past 2)", path, name)
	}
	for _, bad := range []string{"../clip.mp4", `..\clip.mp4`, "a/b.mp4", `a\b.mp4`, "/x.mp4"} {
		if _, _, rerr := videoOutputPath(folder, bad); rerr == nil {
			t.Errorf("videoOutputPath(%q) accepted, want rejection (separators/containment)", bad)
		}
	}
	// Sibling symlink sidecars are rejected outright (not numbered around).
	for _, suffix := range []string{".json", ".jpg"} {
		sub := filepath.Join(folder, "case"+suffix[1:])
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(sub, "clip"+suffix)
		if err := os.Symlink(filepath.Join(sub, "unrelated-target"), link); err != nil {
			t.Logf("symlink creation not permitted (%v), skipping sibling-symlink subcheck", err)
			continue
		}
		if _, _, rerr := videoOutputPath(sub, "clip.mp4"); rerr == nil {
			t.Errorf("videoOutputPath accepted a name whose %s sibling is a symlink", suffix)
		}
	}
	// A broken symlink at the candidate itself (lexists differs from exists).
	sub := filepath.Join(folder, "broken")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sub, "does-not-exist"), filepath.Join(sub, "clip.mp4")); err != nil {
		t.Logf("symlink creation not permitted (%v), skipping broken-symlink subcheck", err)
	} else if _, _, rerr := videoOutputPath(sub, "clip.mp4"); rerr == nil {
		t.Error("videoOutputPath accepted a broken-symlink candidate")
	}
}

// --- phase2: log scrubbing --------------------------------------------------------

func TestPhase5ScrubLogText(t *testing.T) {
	// test_scrub_urls_userinfo_query_fragment_and_known_secrets: URL-borne
	// secrets must never reach the log. Go's scrubLogText replaces whole
	// URLs with <url> (after userinfo redaction).
	value := "failed https://user:password@example.com/path?token=QUERY-SECRET#frag proxy=http://proxy-user:proxy-pass@proxy.local:8080/p?x=1"
	scrubbed := scrubLogText(value)
	if !strings.Contains(scrubbed, "<url>") {
		t.Errorf("scrubbed = %q, want <url> replacement", scrubbed)
	}
	for _, leaked := range []string{
		"user:password", "password", "token=QUERY-SECRET", "QUERY-SECRET",
		"#frag", "proxy-user", "proxy-pass",
	} {
		if strings.Contains(scrubbed, leaked) {
			t.Errorf("scrubbed log leaks %q: %q", leaked, scrubbed)
		}
	}
	// Python's scrubber also removes bare known secrets (cookie values,
	// device id, configured proxy/webhook strings) outside URLs. The Go
	// Server.scrubText harvests them from live state (generic URL-only
	// scrubLogText remains for context-free callers).
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	appState.ApplySettings(map[string]any{"proxy": "http://proxy-user:proxy-pass@proxy.local:8080"})
	if _, ok := appState.AddCookieProfile("login", map[string]any{"sessionid": "COOKIE-SECRET-VALUE"}); !ok {
		t.Fatal("AddCookieProfile failed")
	}
	srv := New(appState, fstest.MapFS{"index.html": {Data: []byte("x")}}, false, t.TempDir())
	withBare := srv.scrubText("cookie=COOKIE-SECRET-VALUE proxy=http://proxy-user:proxy-pass@proxy.local:8080")
	for _, leaked := range []string{"COOKIE-SECRET-VALUE", "proxy-user", "proxy-pass"} {
		if strings.Contains(withBare, leaked) {
			t.Errorf("scrubText leaks bare known secret %q: %q", leaked, withBare)
		}
	}
	if !strings.Contains(withBare, "<redacted>") {
		t.Errorf("scrubText = %q, want <redacted> replacements", withBare)
	}
}
