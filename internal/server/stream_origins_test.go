package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

type originTestEnv struct {
	srv     *Server
	app     *state.State
	main    *httptest.Server
	aux     []*httptest.Server
	origins []string
}

func newOriginTestEnv(t *testing.T, auxCount int, hlsURL string) *originTestEnv {
	t.Helper()
	if hlsURL == "" {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000,URI=\"variant.m3u8\"\nseg0.ts\n")
		}))
		t.Cleanup(upstream.Close)
		hlsURL = upstream.URL + "/index.m3u8"
	}
	flvBytes := []byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00")
	flvBytes = append(flvBytes, flvTestTag(0, []byte("abc"), 18)...)
	flvSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/x-flv")
		_, _ = w.Write(flvBytes)
	}))
	t.Cleanup(flvSrv.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	app := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	web := fstest.MapFS{"index.html": {Data: []byte("<html>ok</html>")}}
	srv := New(app, web, false, t.TempDir())

	main := httptest.NewServer(srv.Handler())
	t.Cleanup(main.Close)
	aux := make([]*httptest.Server, auxCount)
	origins := make([]string, auxCount)
	for i := 0; i < auxCount; i++ {
		aux[i] = httptest.NewServer(srv.PreviewOriginHandler())
		t.Cleanup(aux[i].Close)
		origins[i] = aux[i].URL
	}
	// Include trailing slashes to verify origin normalization.
	srv.SetPreviewOrigins(main.URL+"/", append(append([]string{}, origins...), main.URL))

	app.AddAccount("alice")
	app.SetStreamsForTest("alice", []tiktok.Stream{
		{Label: "SD", URL: flvSrv.URL + "/x.flv", Format: "flv"},
		{Label: "HD", URL: hlsURL, Format: "hls"},
	})
	return &originTestEnv{srv: srv, app: app, main: main, aux: aux, origins: origins}
}

func originTestDo(t *testing.T, ts *httptest.Server, method, path, origin string, extra map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// Live FLV/HLS responses stay open; read only the first chunk.
	buf := make([]byte, 64*1024)
	n, _ := resp.Body.Read(buf)
	resp.Body.Close()
	return resp, string(buf[:n])
}

func TestPreviewOriginsLegacyRelativeURLsWithoutPool(t *testing.T) {
	env := newOriginTestEnv(t, 0, "https://cdn.example/z.m3u8")
	env.srv.SetPreviewOrigins("", nil)

	code, out, _ := call(t, env.main, "GET", "/api/preview/alice?q=0", "")
	if code != 200 || out["mode"] != "flv" || out["url"] != "/stream/alice?q=0" {
		t.Fatalf("legacy flv preview = %d %v", code, out)
	}
	code, out, _ = call(t, env.main, "GET", "/api/preview/alice?q=99", "")
	if code != 200 || out["mode"] != "hls" || out["url"] != "/hls/alice/playlist.m3u8?q=1" {
		t.Fatalf("legacy hls preview = %d %v", code, out)
	}
	resp, body := originTestDo(t, env.main, "GET", "/stream/alice?q=0", "", nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(body, "FLV") {
		t.Fatalf("main stream = %d body=%q", resp.StatusCode, body[:min(len(body), 20)])
	}
	// Non-preview OPTIONS is still 405 with no CORS advertisement.
	resp, _ = originTestDo(t, env.main, "OPTIONS", "/api/accounts", "https://evil.example", nil)
	if resp.StatusCode != 405 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("OPTIONS /api/accounts = %d ACAO=%q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}
}

func TestPreviewOriginsAllocationSpreadAcrossAuxOrigins(t *testing.T) {
	env := newOriginTestEnv(t, 12, "https://cdn.example/z.m3u8")
	wantPath := map[string]string{
		"/stream/alice?q=0":            "flv",
		"/hls/alice/playlist.m3u8?q=1": "hls",
	}
	counts := map[string]int{}
	for i := 0; i < 36; i++ {
		code, out, _ := call(t, env.main, "GET", "/api/preview/alice?q=0", "")
		if code != 200 {
			t.Fatalf("preview %d = %d %v", i, code, out)
		}
		u, _ := out["url"].(string)
		matched := false
		for _, origin := range env.origins {
			for suffix, mode := range wantPath {
				if u == origin+suffix && out["mode"] == mode {
					counts[origin]++
					matched = true
				}
			}
		}
		if !matched {
			t.Fatalf("preview %d returned unexpected url %q", i, u)
		}
	}
	if len(counts) != len(env.origins) {
		t.Fatalf("used %d origins, want all %d: %v", len(counts), len(env.origins), counts)
	}
	for origin, n := range counts {
		if n < 2 || n > 4 {
			t.Errorf("origin %s got %d previews, want even spread (3)", origin, n)
		}
	}
}

func TestPreviewOriginsMainServesNoMedia(t *testing.T) {
	env := newOriginTestEnv(t, 3, "")
	for _, method := range []string{"GET", "HEAD"} {
		for _, p := range []string{"/stream/alice?q=0", "/hls/alice/playlist.m3u8?q=1"} {
			resp, _ := originTestDo(t, env.main, method, p, "https://evil.example", nil)
			if resp.StatusCode != 404 {
				t.Errorf("main %s %s = %d, want 404", method, p, resp.StatusCode)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("main %s %s ACAO = %q, want empty for foreign origin", method, p, got)
			}
		}
	}
	resp, _ := originTestDo(t, env.main, "GET", "/api/health", "", nil)
	if resp.StatusCode != 200 {
		t.Errorf("main /api/health = %d, want 200", resp.StatusCode)
	}
}

func TestPreviewOriginsCORSAndPreflight(t *testing.T) {
	env := newOriginTestEnv(t, 3, "")
	aux := env.aux[0]

	for _, p := range []string{"/stream/alice?q=0", "/hls/alice/playlist.m3u8?q=1"} {
		resp, _ := originTestDo(t, aux, "GET", p, env.main.URL, nil)
		if resp.StatusCode != 200 {
			t.Fatalf("aux GET %s = %d", p, resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != env.main.URL {
			t.Errorf("aux GET %s ACAO = %q, want %q", p, got, env.main.URL)
		}
		if vary := resp.Header.Get("Vary"); !strings.Contains(strings.ToLower(vary), "origin") {
			t.Errorf("aux GET %s Vary = %q, want Origin", p, vary)
		}
		if expose := resp.Header.Get("Access-Control-Expose-Headers"); !strings.Contains(expose, "Content-Length") {
			t.Errorf("aux GET %s Expose-Headers = %q", p, expose)
		}
		for _, origin := range []string{"", "https://evil.example", env.aux[1].URL} {
			resp, _ := originTestDo(t, aux, "GET", p, origin, nil)
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("aux GET %s origin=%q ACAO = %q, want empty", p, origin, got)
			}
		}
		// CORS headers also apply to error responses on preview routes.
		resp, _ = originTestDo(t, aux, "GET", strings.Replace(p, "alice", "ghost", 1), env.main.URL, nil)
		if resp.StatusCode != 404 || resp.Header.Get("Access-Control-Allow-Origin") != env.main.URL {
			t.Errorf("aux error %s = %d ACAO=%q", p, resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
		}
	}

	for _, p := range []string{"/stream/alice?q=0", "/hls/alice/asset?q=1&u=https%3A%2F%2Fcdn.example%2Fseg.ts"} {
		resp, _ := originTestDo(t, aux, "OPTIONS", p, env.main.URL, map[string]string{
			"Access-Control-Request-Method":  "GET",
			"Access-Control-Request-Headers": "Range",
		})
		if resp.StatusCode != 204 {
			t.Fatalf("aux OPTIONS %s = %d, want 204", p, resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != env.main.URL {
			t.Errorf("aux OPTIONS %s ACAO = %q", p, got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Methods"); got != "GET, HEAD, OPTIONS" {
			t.Errorf("aux OPTIONS %s Allow-Methods = %q", p, got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Headers"); got != "Range" {
			t.Errorf("aux OPTIONS %s Allow-Headers = %q", p, got)
		}
		resp, _ = originTestDo(t, aux, "OPTIONS", p, "https://evil.example", nil)
		if resp.StatusCode != 204 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("foreign OPTIONS %s = %d ACAO=%q", p, resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
		}
	}

	// Non-preview routes are restricted on aux listeners; main keeps 405.
	resp, _ := originTestDo(t, aux, "GET", "/api/health", env.main.URL, nil)
	if resp.StatusCode != 404 {
		t.Errorf("aux /api/health = %d, want 404", resp.StatusCode)
	}
	resp, _ = originTestDo(t, aux, "OPTIONS", "/api/accounts", env.main.URL, nil)
	if resp.StatusCode != 404 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("aux OPTIONS /api/accounts = %d ACAO=%q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}
	resp, _ = originTestDo(t, env.main, "OPTIONS", "/api/accounts", "https://evil.example", nil)
	if resp.StatusCode != 405 || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("main OPTIONS /api/accounts = %d ACAO=%q, want 405 no ACAO", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"))
	}
	// Host guard still applies on aux listeners.
	req, _ := http.NewRequest("GET", aux.URL+"/stream/alice?q=0", nil)
	req.Host = strings.TrimPrefix(env.main.URL, "http://")
	hostResp, err := aux.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	hostResp.Body.Close()
	if hostResp.StatusCode != 403 {
		t.Errorf("aux spoofed host = %d, want 403", hostResp.StatusCode)
	}
}

func TestPreviewOriginsHLSPlaylistUsesRelativeAssetURLs(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = io.WriteString(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000,URI=\"variant.m3u8\"\nseg0.ts\n")
	}))
	defer upstream.Close()

	env := newOriginTestEnv(t, 2, upstream.URL+"/index.m3u8")
	resp, body := originTestDo(t, env.aux[0], "GET", "/hls/alice/playlist.m3u8?q=1", env.main.URL, nil)
	if resp.StatusCode != 200 || resp.Header.Get("Access-Control-Allow-Origin") != env.main.URL {
		t.Fatalf("playlist = %d ACAO=%q body=%q", resp.StatusCode, resp.Header.Get("Access-Control-Allow-Origin"), body)
	}
	for _, line := range strings.Split(strings.TrimSpace(body), "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, "/hls/alice/asset?q=1&u=") {
			t.Errorf("rewritten playlist line %q is not a relative /hls/asset URL", line)
		}
	}
	if !strings.Contains(body, `URI="/hls/alice/asset?q=1&u=`) {
		t.Errorf("variant URI not rewritten to relative /hls/asset: %q", body)
	}
}
