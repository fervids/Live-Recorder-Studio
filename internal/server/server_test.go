package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	web := fstest.MapFS{
		"index.html":    {Data: []byte("<html>studio</html>")},
		"app.js":        {Data: []byte("console.log(1)")},
		"vendor/hls.js": {Data: []byte("hls")},
	}
	srv := New(appState, web, false, t.TempDir())
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
}

func call(t *testing.T, ts *httptest.Server, method, path, body string) (int, map[string]any, http.Header) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, ts.URL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return resp.StatusCode, out, resp.Header
}

func TestHealthAndBootstrapShapes(t *testing.T) {
	ts := newTestServer(t)
	code, health, _ := call(t, ts, "GET", "/api/health", "")
	if code != 200 || health["ok"] != true || health["version"] != state.Version {
		t.Fatalf("health = %d %v", code, health)
	}
	for _, k := range []string{"free_bytes", "total_bytes", "free_gb", "ffmpeg_available", "encoder", "recording_jobs", "accounts", "live_accounts", "output_dir", "test_build"} {
		if _, ok := health[k]; !ok {
			t.Errorf("health missing %q", k)
		}
	}
	code, boot, _ := call(t, ts, "GET", "/api/bootstrap", "")
	if code != 200 {
		t.Fatalf("bootstrap code %d", code)
	}
	for _, k := range []string{"version", "update", "test_build", "accounts", "settings", "stats", "recordings", "storage_bytes", "logs", "storage", "telemetry", "discord"} {
		if _, ok := boot[k]; !ok {
			t.Errorf("bootstrap missing %q", k)
		}
	}
	logs, _ := boot["logs"].([]any)
	if len(logs) == 0 {
		t.Fatal("bootstrap logs empty, want at least 'State loaded.'")
	}
	first, _ := logs[0].(map[string]any)
	if first["message"] != "State loaded." {
		t.Errorf("first log = %v", first)
	}
}

func TestSettingsPutRules(t *testing.T) {
	ts := newTestServer(t)
	// String-bool coercion ("false" string must really turn it off) + clamp.
	code, out, _ := call(t, ts, "PUT", "/api/settings", `{"telemetry_enabled":"false","poll_interval":10}`)
	if code != 200 {
		t.Fatalf("PUT settings = %d %v", code, out)
	}
	settings, _ := out["settings"].(map[string]any)
	if settings["telemetry_enabled"] != false {
		t.Errorf("telemetry_enabled = %v, want false", settings["telemetry_enabled"])
	}
	if settings["poll_interval"] != float64(65) {
		t.Errorf("poll_interval = %v, want clamped 65", settings["poll_interval"])
	}

	cases := []struct {
		body string
		msg  string
	}{
		{`{"encoder":"bogus"}`, "encoder must be a supported encoder name"},
		{`{"output_dir":"C:\\Windows"}`, "output_dir is not an acceptable directory"},
		{`{"locale":"english"}`, "locale must be in xx-YY format (e.g. en-US)"},
		{`{"theme":123}`, "theme must be a string"},
		{`{"http2_enabled":"yes"}`, "http2_enabled must be a boolean"},
		{`{"poll_interval":true}`, "poll_interval must be a number"},
		{`{"discord_client_id":"abc"}`, "discord_client_id must be the numeric Discord Application ID"},
		{`{"webhook_url":"http://example.com/hook"}`, "Invalid webhook_url"},
		{`{"fingerprint_profile":"chrome999"}`, "fingerprint_profile must be one of: chrome136, chrome142, chrome145, chrome146, chrome150, chrome151, chrome152"},
	}
	for _, tc := range cases {
		code, out, _ := call(t, ts, "PUT", "/api/settings", tc.body)
		if code != 400 || out["error"] != tc.msg {
			t.Errorf("PUT %s = %d %v, want 400 %q", tc.body, code, out["error"], tc.msg)
		}
	}

	// Window material mirror sync.
	code, out, _ = call(t, ts, "PUT", "/api/settings", `{"liquid_glass":true}`)
	settings, _ = out["settings"].(map[string]any)
	if code != 200 || settings["window_material"] != "liquid_glass" || settings["liquid_glass"] != true {
		t.Errorf("liquid_glass PUT = %d %v", code, settings)
	}
	code, out, _ = call(t, ts, "PUT", "/api/settings", `{"window_material":"mica"}`)
	settings, _ = out["settings"].(map[string]any)
	if code != 200 || settings["window_material"] != "mica" || settings["liquid_glass"] != false {
		t.Errorf("mica PUT = %d %v", code, settings)
	}
	// Every theme saves; an unknown one falls back to dark.
	for theme := range state.Themes {
		_, out, _ = call(t, ts, "PUT", "/api/settings", `{"theme":"`+theme+`"}`)
		if settings, _ = out["settings"].(map[string]any); settings["theme"] != theme {
			t.Errorf("theme %q saved as %v", theme, settings["theme"])
		}
	}
	_, out, _ = call(t, ts, "PUT", "/api/settings", `{"theme":"neon"}`)
	if settings, _ = out["settings"].(map[string]any); settings["theme"] != "dark" {
		t.Errorf("unknown theme saved as %v", settings["theme"])
	}
}

// The theme names live in Go, the picker, the light list and the stylesheet.
func TestThemeNamesAgree(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../../web/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	html, css, js := read("index.html"), read("styles.css"), read("app.js")
	_, lights, _ := strings.Cut(js, "LIGHT_THEMES = new Set([")
	lights, _, _ = strings.Cut(lights, "]")
	for theme, light := range state.Themes {
		if !strings.Contains(html, `name="theme" value="`+theme+`"`) || !strings.Contains(css, `.theme-swatch[data-palette="`+theme+`"]`) {
			t.Errorf("theme %q is missing from the picker or the stylesheet", theme)
		}
		if strings.Contains(lights, `"`+theme+`"`) != light {
			t.Errorf("theme %q: app.js and Go disagree on light or dark", theme)
		}
	}
	if n := strings.Count(html, `name="theme" value="`); n != len(state.Themes) {
		t.Errorf("picker offers %d themes, Go knows %d", n, len(state.Themes))
	}
}

func TestGridMaxTilesClamp(t *testing.T) {
	ts := newTestServer(t)
	cases := []struct {
		body string
		want float64
	}{
		{`{}`, 16},
		{`{"grid_max_tiles":1}`, 1},
		{`{"grid_max_tiles":9}`, 9},
		{`{"grid_max_tiles":36}`, 36},
		{`{"grid_max_tiles":37}`, 36},
		{`{"grid_max_tiles":0}`, 1},
	}
	for _, tc := range cases {
		code, out, _ := call(t, ts, "PUT", "/api/settings", tc.body)
		if code != 200 {
			t.Fatalf("PUT %s = %d %v, want 200", tc.body, code, out)
		}
		settings, _ := out["settings"].(map[string]any)
		if settings["grid_max_tiles"] != tc.want {
			t.Errorf("PUT %s grid_max_tiles = %v, want %v", tc.body, settings["grid_max_tiles"], tc.want)
		}
	}
}

func TestAccountsCRUD(t *testing.T) {
	ts := newTestServer(t)
	code, out, _ := call(t, ts, "POST", "/api/accounts", `{"username":"@Alice_1"}`)
	if code != 200 {
		t.Fatalf("add = %d %v", code, out)
	}
	acc, _ := out["account"].(map[string]any)
	if acc["username"] != "Alice_1" {
		t.Fatalf("account = %v", acc)
	}
	// Duplicate add returns the existing account.
	code, out, _ = call(t, ts, "POST", "/api/accounts", `{"username":"alice_1"}`)
	acc2, _ := out["account"].(map[string]any)
	if code != 200 || acc2["cookie_profile"] != acc["cookie_profile"] {
		t.Errorf("dup add = %d %v vs %v", code, acc2, acc)
	}
	// Strict priority: float token and non-numeric reject; "7" string ok.
	code, out, _ = call(t, ts, "PATCH", "/api/accounts/Alice_1", `{"priority":1.9}`)
	if code != 400 || out["error"] != "priority must be an integer" {
		t.Errorf("patch float priority = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "PATCH", "/api/accounts/Alice_1", `{"priority":"7","auto_record":"false"}`)
	acc, _ = out["account"].(map[string]any)
	if code != 200 || acc["priority"] != float64(7) || acc["auto_record"] != false {
		t.Errorf("patch ok = %d %v", code, acc)
	}
	// Missing account PATCH → 404 (after 7.7.11 fix).
	code, out, _ = call(t, ts, "PATCH", "/api/accounts/ghost", `{"priority":1}`)
	if code != 404 || out["error"] != "Account not found" {
		t.Errorf("patch missing = %d %v", code, out)
	}
	// Invalid add.
	code, _, _ = call(t, ts, "POST", "/api/accounts", `{"username":"bad name!"}`)
	if code != 400 {
		t.Errorf("invalid add = %d, want 400", code)
	}
	// Reorder validation.
	code, out, _ = call(t, ts, "POST", "/api/accounts/reorder", `{"order":"nope"}`)
	if code != 400 || out["error"] != "order must be a list of usernames" {
		t.Errorf("reorder = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "DELETE", "/api/accounts/Alice_1", "")
	if code != 200 || out["ok"] != true {
		t.Errorf("delete = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/accounts", "")
	accts, _ := out["accounts"].([]any)
	if code != 200 || len(accts) != 0 {
		t.Errorf("accounts after delete = %d %v", code, out)
	}
}

func TestAccountsBulkDeleteAndAutoRecord(t *testing.T) {
	ts := newTestServer(t)
	for _, name := range []string{"alpha", "beta", "gamma", "delta"} {
		code, out, _ := call(t, ts, "POST", "/api/accounts", fmt.Sprintf(`{"username":%q}`, name))
		if code != 200 {
			t.Fatalf("add %s = %d %v", name, code, out)
		}
	}

	// Invalid inputs are rejected without touching accounts.
	code, out, _ := call(t, ts, "POST", "/api/accounts/bulk-delete", `{"names":"alpha"}`)
	if code != 400 || out["error"] != "names must be a list of usernames" {
		t.Errorf("bulk-delete bad names = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-delete", `{"names":["alpha",2]}`)
	if code != 400 || out["error"] != "names must be a list of usernames" {
		t.Errorf("bulk-delete mixed names = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-auto-record", `{"names":"alpha","enabled":true}`)
	if code != 400 || out["error"] != "names must be a list of usernames" {
		t.Errorf("bulk-auto bad names = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-auto-record", `{"names":["alpha"]}`)
	if code != 400 || out["error"] != "enabled must be true or false" {
		t.Errorf("bulk-auto missing enabled = %d %v", code, out)
	}

	// Bulk auto-record: dedupes, ignores missing accounts, preserves order.
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-auto-record",
		`{"names":["alpha","beta","missing","ALPHA"],"enabled":true}`)
	updated, _ := out["updated"].([]any)
	if code != 200 || out["ok"] != true || len(updated) != 2 || updated[0] != "alpha" || updated[1] != "beta" {
		t.Fatalf("bulk-auto = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/accounts", "")
	accts, _ := out["accounts"].([]any)
	auto := map[string]bool{}
	order := []string{}
	for _, item := range accts {
		m, _ := item.(map[string]any)
		name := fmt.Sprint(m["username"])
		order = append(order, name)
		auto[name], _ = m["auto_record"].(bool)
	}
	if strings.Join(order, ",") != "alpha,beta,gamma,delta" ||
		!auto["alpha"] || !auto["beta"] || auto["gamma"] || auto["delta"] {
		t.Errorf("accounts after bulk-auto: order=%v auto=%v", order, auto)
	}
	// Turning auto-record off works too.
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-auto-record",
		`{"names":["alpha"],"enabled":false}`)
	if code != 200 || len(out["updated"].([]any)) != 1 {
		t.Errorf("bulk-auto off = %d %v", code, out)
	}

	// Bulk delete removes all selected accounts atomically and keeps the rest.
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-delete",
		`{"names":["alpha","gamma","missing","ALPHA"]}`)
	removed, _ := out["removed"].([]any)
	if code != 200 || out["ok"] != true || len(removed) != 2 ||
		removed[0] != "alpha" || removed[1] != "gamma" {
		t.Fatalf("bulk-delete = %d %v", code, out)
	}
	code, out, _ = call(t, ts, "GET", "/api/accounts", "")
	accts, _ = out["accounts"].([]any)
	order = order[:0]
	for _, item := range accts {
		m, _ := item.(map[string]any)
		order = append(order, fmt.Sprint(m["username"]))
	}
	if code != 200 || strings.Join(order, ",") != "beta,delta" {
		t.Errorf("accounts after bulk-delete = %d %v, want beta,delta", code, order)
	}
	// Repeating is an idempotent no-op.
	code, out, _ = call(t, ts, "POST", "/api/accounts/bulk-delete", `{"names":["alpha","gamma"]}`)
	if removed, _ := out["removed"].([]any); code != 200 || len(removed) != 0 {
		t.Errorf("repeat bulk-delete = %d %v, want empty removed", code, out)
	}
}

func TestGuards(t *testing.T) {
	ts := newTestServer(t)

	// Foreign Host → 403 on GET.
	req, _ := http.NewRequest("GET", ts.URL+"/api/health", nil)
	req.Host = "evil.example:1234"
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("foreign host = %d, want 403", resp.StatusCode)
	}

	// Foreign Origin on mutation → 403.
	req, _ = http.NewRequest("POST", ts.URL+"/api/logs/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Errorf("foreign origin = %d, want 403", resp.StatusCode)
	}

	// Wrong content type → 415.
	req, _ = http.NewRequest("POST", ts.URL+"/api/logs/clear", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "text/plain")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 415 {
		t.Errorf("wrong ctype = %d, want 415", resp.StatusCode)
	}

	// Oversized body → 413.
	big := strings.Repeat("x", 1024*1024+1)
	code, out, _ := call(t, ts, "PUT", "/api/settings", big)
	if code != 413 || out["error"] != "Payload Too Large" {
		t.Errorf("oversized = %d %v, want 413", code, out)
	}
}

func TestStaticAndNotFound(t *testing.T) {
	ts := newTestServer(t)
	resp, err := ts.Client().Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "studio") {
		t.Errorf("GET / = %d %q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("index ctype = %q", ct)
	}
	code, _, hdr := call(t, ts, "GET", "/app.js", "")
	if code != 200 || hdr.Get("Content-Type") != "application/javascript" {
		t.Errorf("app.js = %d ct=%q", code, hdr.Get("Content-Type"))
	}
	code, out, _ := call(t, ts, "GET", "/api/nope", "")
	if code != 404 || out["error"] != "Not found" {
		t.Errorf("unknown = %d %v", code, out)
	}
}

func TestSSEHelloFrame(t *testing.T) {
	ts := newTestServer(t)
	resp, err := ts.Client().Get(ts.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("sse ctype = %q", ct)
	}
	type res struct{ s string }
	ch := make(chan res, 1)
	go func() {
		r := bufio.NewReader(resp.Body)
		got := ""
		for !strings.Contains(got, state.Version) {
			line, err := r.ReadString('\n')
			if err != nil {
				break
			}
			got += line
		}
		ch <- res{got}
	}()
	select {
	case got := <-ch:
		if !strings.Contains(got.s, "retry: 2000") || !strings.Contains(got.s, `"version":"`+state.Version+`"`) {
			t.Errorf("sse preamble = %q", got.s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for SSE hello")
	}
}

// A missing drawing shows as an empty gap, with no error anywhere.
func TestIconsAgree(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "web", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	html := read("index.html")
	drawn, used := map[string]bool{}, map[string]bool{}
	for _, m := range regexp.MustCompile(`<symbol id="i-([\w-]+)"`).FindAllStringSubmatch(html, -1) {
		drawn[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`href="#i-([\w-]+)"/>|icon\("([\w-]+)"\)`).FindAllStringSubmatch(html+read("app.js"), -1) {
		used[m[1]+m[2]] = true
	}
	if len(used) == 0 || !reflect.DeepEqual(drawn, used) {
		t.Fatalf("icons drawn and used differ:\ndrawn %v\nused  %v", drawn, used)
	}
}
