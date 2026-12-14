package stream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// --- helpers ---------------------------------------------------------------

func newTestFetcher(client *http.Client) *Fetcher {
	if client == nil {
		client = &http.Client{}
	}
	return &Fetcher{
		profile:       fingerprint.DefaultProfile(),
		plainOverride: client,
	}
}

func flvHeader() []byte {
	return []byte("FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00")
}

func flvTag(ts int64, data []byte, tagType byte) []byte {
	size := len(data)
	out := []byte{
		tagType,
		byte((size >> 16) & 0xff), byte((size >> 8) & 0xff), byte(size & 0xff),
		byte((ts >> 16) & 0xff), byte((ts >> 8) & 0xff), byte(ts & 0xff), byte((ts >> 24) & 0xff),
		0, 0, 0,
	}
	out = append(out, data...)
	total := 11 + size
	out = append(out, byte((total>>24)&0xff), byte((total>>16)&0xff), byte((total>>8)&0xff), byte(total&0xff))
	return out
}

// tagTimestamp reads the timestamp of tag index in a normalized stream
// whose tags all carry 3-byte payloads (18 bytes per tag, after the
// 13-byte FLV header + PreviousTagSize0).
func tagTimestamp(out []byte, index int) int64 {
	tag := out[13+index*18:]
	return int64(tag[4])<<16 | int64(tag[5])<<8 | int64(tag[6]) | int64(tag[7])<<24
}

func proxiedTarget(t *testing.T, line string) (path string, query url.Values) {
	t.Helper()
	u, err := url.Parse(line)
	if err != nil {
		t.Fatalf("proxied line %q does not parse: %v", line, err)
	}
	return u.Path, u.Query()
}

// --- FetchPlaylist ---------------------------------------------------------

func TestFetchPlaylistRewriting(t *testing.T) {
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/master.m3u8", func(w http.ResponseWriter, r *http.Request) {
		abs := srv.URL + "/abs/seg1.ts?tok=a&b=c"
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1280000\nvariant/index.m3u8\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"%s\"\n", abs)
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	text, err := f.FetchPlaylist(context.Background(), srv.URL+"/master.m3u8", "creator", 2)
	if err != nil {
		t.Fatalf("FetchPlaylist: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines:\n%s", len(lines), text)
	}
	if lines[0] != "#EXTM3U" {
		t.Errorf("line0 = %q, want untouched #EXTM3U", lines[0])
	}
	if lines[1] != "#EXT-X-STREAM-INF:BANDWIDTH=1280000" {
		t.Errorf("line1 = %q, want untouched stream-inf", lines[1])
	}
	if lines[3] != "#EXT-X-INDEPENDENT-SEGMENTS" {
		t.Errorf("line3 = %q, want untouched", lines[3])
	}
	path, q := proxiedTarget(t, lines[2])
	if path != "/hls/creator/asset" || q.Get("q") != "2" {
		t.Errorf("variant line = %q path=%q q=%q", lines[2], path, q.Get("q"))
	}
	if got, want := q.Get("u"), srv.URL+"/variant/index.m3u8"; got != want {
		t.Errorf("variant u = %q, want %q", got, want)
	}

	// URI= inside a # line is rewritten in place, rest of line preserved.
	if !strings.HasPrefix(lines[4], "#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"a\",URI=\"/hls/creator/asset?q=2&u=") {
		t.Errorf("media line = %q", lines[4])
	}
	uriPart := lines[4][strings.Index(lines[4], "URI=\"")+5 : len(lines[4])-1]
	_, mq := proxiedTarget(t, uriPart)
	if got, want := mq.Get("u"), srv.URL+"/abs/seg1.ts?tok=a&b=c"; got != want {
		t.Errorf("media u = %q, want %q", got, want)
	}
	if !strings.HasSuffix(text, "\n") {
		t.Error("playlist does not end with newline")
	}
}

func TestFetchPlaylistRedirectResolution(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/a/playlist.m3u8", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/b/variant.m3u8", http.StatusFound)
	})
	mux.HandleFunc("/b/variant.m3u8", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "#EXTM3U\n#EXTINF:4.0,\nseg1.ts\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n/abs.ts\n")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	// Username with a space exercises Python quote() (%20, safe="/").
	text, err := f.FetchPlaylist(context.Background(), srv.URL+"/a/playlist.m3u8", "some user", 0)
	if err != nil {
		t.Fatalf("FetchPlaylist: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("got %d lines:\n%s", len(lines), text)
	}
	if !strings.HasPrefix(lines[2], "/hls/some%20user/asset?q=0&u=") {
		t.Errorf("segment line = %q", lines[2])
	}
	_, q := proxiedTarget(t, lines[2])
	if got, want := q.Get("u"), srv.URL+"/b/seg1.ts"; got != want {
		t.Errorf("segment u = %q, want %q (resolved against redirected /b/ URL)", got, want)
	}
	uriPart := lines[3][strings.Index(lines[3], "URI=\"")+5 : len(lines[3])-1]
	_, kq := proxiedTarget(t, uriPart)
	if got, want := kq.Get("u"), srv.URL+"/b/key.bin"; got != want {
		t.Errorf("key u = %q, want %q", got, want)
	}
	_, aq := proxiedTarget(t, lines[4])
	if got, want := aq.Get("u"), srv.URL+"/abs.ts"; got != want {
		t.Errorf("abs u = %q, want %q", got, want)
	}
}

// --- PipeFLV ---------------------------------------------------------------

func TestPipeFLVReconnectSplice(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		w.Header().Set("Content-Type", "video/x-flv")
		if n == 1 {
			body := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
			body = append(body, flvTag(40, []byte("abc"), 18)...)
			_, _ = w.Write(body)
			return // CDN closes the connection: preview must reopen it
		}
		body := append(flvHeader(), flvTag(0, []byte("abc"), 18)...)
		body = append(body, flvTag(40, []byte("abc"), 18)...)
		body = append(body, flvTag(80, []byte("abc"), 18)...)
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	var out []byte
	var stopped atomic.Bool
	var splices []int
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(data []byte) error {
			out = append(out, data...)
			// 13 header + 5 tags * 18 = 103 bytes once spliced.
			if len(out) >= 13+5*18 {
				stopped.Store(true)
			}
			return nil
		},
		func() bool { return stopped.Load() },
		func(n int) { splices = append(splices, n) },
		true,
	)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("upstream requests = %d, want 2 (reconnect)", got)
	}
	if len(out) != 13+5*18 {
		t.Fatalf("output bytes = %d, want %d", len(out), 13+5*18)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("second FLV header leaked into output")
	}
	want := []int64{0, 40, 80, 120, 160}
	for i, w := range want {
		if got := tagTimestamp(out, i); got != w {
			t.Errorf("ts[%d] = %d, want %d", i, got, w)
		}
	}
	if len(splices) == 0 || splices[len(splices)-1] != 1 {
		t.Errorf("onSplice calls = %v, want final count 1", splices)
	}
}

func TestPipeFLVShouldStopPrompt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(flvHeader())
		_, _ = w.Write(flvTag(0, []byte("abc"), 18))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done() // hold the stream open
	}))
	defer srv.Close()

	var stopped atomic.Bool
	f := newTestFetcher(srv.Client())
	done := make(chan error, 1)
	go func() {
		done <- f.PipeFLV(context.Background(), srv.URL+"/live.flv",
			func(data []byte) error {
				stopped.Store(true)
				return nil
			},
			func() bool { return stopped.Load() },
			nil,
			true,
		)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("PipeFLV error = %v, want nil on stop", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PipeFLV did not stop promptly after shouldStop fired")
	}
}

func TestPipeFLVHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/gone.flv",
		func([]byte) error { return nil }, nil, nil, false)
	var statusErr *tiktok.HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.Code != 404 {
		t.Fatalf("err = %v, want HTTPStatusError 404", err)
	}
}

// --- Allowed ---------------------------------------------------------------

func TestAllowedRejectsWithoutDNS(t *testing.T) {
	// All of these are refused before any DNS lookup.
	cases := map[string]bool{
		"http://v16.tiktokcdn.com/a.flv":        false, // scheme
		"https://user:pass@v16.tiktokcdn.com/a": false, // userinfo
		"https://user@v16.tiktokcdn.com/a":      false, // userinfo
		"https://v16.tiktokcdn.com:8443/a.flv":  false, // non-443 port
		"https://127.0.0.1/a.flv":               false, // not allowlisted
		"https://evil.example/a.flv":            false, // not allowlisted
		"https://tiktok.evil.example/a.flv":     false, // lookalike suffix
		"https://nottiktokcdn.com/a.flv":        false, // label-boundary suffix
		"ftp://v16.tiktokcdn.com/a.flv":         false, // scheme
		"not a url":                             false,
		"":                                      false,
		"https://v16.tiktokcdn.com:443/a.flv":   true, // needs DNS below; placeholder fixed isolation
	}
	// The :443 case is exercised under the DNS stub below; drop it here so
	// this test performs no external lookups.
	delete(cases, "https://v16.tiktokcdn.com:443/a.flv")
	for raw, want := range cases {
		if got := Allowed(raw); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestAllowedWithStubbedDNS(t *testing.T) {
	orig := dnsLookupIPAddr
	defer func() { dnsLookupIPAddr = orig }()

	public := []netip.Addr{netip.MustParseAddr("93.184.216.34")}
	dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return public, nil
	}
	if !Allowed("https://v16.tiktokcdn.com/a.flv") {
		t.Error("public tiktokcdn host should be allowed")
	}
	if !Allowed("https://v16.tiktokcdn.com:443/a.flv") {
		t.Error("explicit :443 should be allowed")
	}
	if !Allowed("https://tiktokcdn.com/a.flv") {
		t.Error("apex allowlisted host should be allowed")
	}

	// One private answer poisons the whole set (mixed A/AAAA mirror).
	dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")}, nil
	}
	if Allowed("https://v16.tiktokcdn.com/a.flv") {
		t.Error("mixed public+private answers must be refused")
	}

	dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return nil, fmt.Errorf("no such host")
	}
	if Allowed("https://v16.tiktokcdn.com/a.flv") {
		t.Error("DNS failure must be refused")
	}

	dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, nil
	}
	if Allowed("https://v16.tiktokcdn.com/a.flv") {
		t.Error("v4-mapped loopback answer must be refused")
	}
}

func TestUnsafeAddress(t *testing.T) {
	for _, ip := range []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1",
		"100.64.0.1", "0.0.0.0", "::1", "fe80::1", "fc00::1", "ff02::1",
		"::", "192.0.2.1", "not-an-ip", "10.0.0.1%eth0",
	} {
		if !unsafeAddress(ip) {
			t.Errorf("unsafeAddress(%q) = false, want true", ip)
		}
	}
	if unsafeAddress("93.184.216.34") {
		t.Error("public IPv4 flagged unsafe")
	}
	if unsafeAddress("2606:4700:4700::1111") {
		t.Error("public IPv6 flagged unsafe")
	}
}

// --- PipeAsset -------------------------------------------------------------

func allowAllForTest(t *testing.T) {
	t.Helper()
	orig := allowedChecker
	allowedChecker = func(string) bool { return true }
	t.Cleanup(func() { allowedChecker = orig })
}

func TestPipeAsset404(t *testing.T) {
	allowAllForTest(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("nope"))
	}))
	defer srv.Close()

	wrote := false
	f := newTestFetcher(srv.Client())
	err := f.PipeAsset(context.Background(), srv.URL+"/missing.ts",
		func([]byte) error { wrote = true; return nil }, nil)
	var statusErr *tiktok.HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.Code != 404 {
		t.Fatalf("err = %v, want HTTPStatusError 404", err)
	}
	if wrote {
		t.Error("404 body must not be written to the client")
	}
	if requests.Load() != 1 {
		t.Errorf("upstream requests = %d, want 1", requests.Load())
	}
}

func TestPipeAssetDisallowed(t *testing.T) {
	// Default checker: the httptest URL itself is never allowed (http,
	// loopback, non-443 port), so no upstream request may happen.
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
	}))
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	err := f.PipeAsset(context.Background(), srv.URL+"/seg.ts",
		func([]byte) error { return nil }, nil)
	if !errors.Is(err, errDisallowedURL) {
		t.Fatalf("err = %v, want disallowed error", err)
	}
	if requests.Load() != 0 {
		t.Errorf("upstream requests = %d, want 0 for disallowed URL", requests.Load())
	}
}

func TestPipeAssetStoppedPrompt(t *testing.T) {
	allowAllForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("segment-bytes"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	var stoppedFlag atomic.Bool
	var got []byte
	f := newTestFetcher(srv.Client())
	done := make(chan error, 1)
	go func() {
		done <- f.PipeAsset(context.Background(), srv.URL+"/seg.ts",
			func(data []byte) error {
				got = append(got, data...)
				stoppedFlag.Store(true)
				return nil
			},
			func() bool { return stoppedFlag.Load() })
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("PipeAsset error = %v, want nil on stop", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("PipeAsset did not stop promptly after shouldStop fired")
	}
	if string(got) == "" {
		t.Error("expected the first chunk to be written before stopping")
	}
}

// --- FetchStreams / shutdown ------------------------------------------------

type fakeResolver struct {
	streams []tiktok.Stream
	payload map[string]any
	urls    []string
	err     error
}

func (r *fakeResolver) ResolveStream(ctx context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	return len(r.streams) > 0, r.payload, r.streams, r.err
}
func (r *fakeResolver) GetRoomIDFromUser(ctx context.Context, user string) (string, error) {
	return "12345", nil
}
func (r *fakeResolver) GetLiveURLs(ctx context.Context, roomID, user string) ([]string, error) {
	return r.urls, nil
}

func TestFetchStreamsPrimaryAndFallback(t *testing.T) {
	f := newTestFetcher(nil)
	primary := &fakeResolver{streams: []tiktok.Stream{{Label: "HD", URL: "https://cdn/a.flv", Format: "flv", Level: 3}}}
	got, err := f.FetchStreams(context.Background(), primary, "creator")
	if err != nil || len(got) != 1 || got[0].Label != "HD" {
		t.Fatalf("primary: got=%v err=%v", got, err)
	}

	fallback := &fakeResolver{urls: []string{"https://cdn/b.m3u8", "https://cdn/a.flv"}}
	got, err = f.FetchStreams(context.Background(), fallback, "creator")
	if err != nil {
		t.Fatalf("fallback err: %v", err)
	}
	if len(got) != 2 || got[0].Format != "hls" || got[0].Label != "Stream 1" || got[1].Level != -1 {
		t.Errorf("fallback = %+v", got)
	}
}

func TestShutdownFlagAndFetcherCache(t *testing.T) {
	defer ResetShutdown()
	SignalShutdown()
	if !IsShuttingDown() {
		t.Fatal("IsShuttingDown = false after SignalShutdown")
	}
	ResetShutdown()
	if IsShuttingDown() {
		t.Fatal("IsShuttingDown = true after ResetShutdown")
	}

	// Same key returns the same cached Fetcher; Invalidate drops it.
	a := NewFetcher(nil, "dev1", "", fingerprint.DefaultProfile())
	b := NewFetcher(nil, "dev1", "", fingerprint.DefaultProfile())
	if a != b {
		t.Fatal("NewFetcher did not return the cached instance for the same key")
	}
	Invalidate(nil, "dev1", "")
	c := NewFetcher(nil, "dev1", "", fingerprint.DefaultProfile())
	if c == a {
		t.Fatal("Invalidate did not drop the cached Fetcher")
	}
	c.Close() // leave no cached state for other tests
}
