package stream

// Phase 5 ports from tests/test_preview_timestamps.py (remaining cases):
// single-response splice, non-FLV passthrough, empty-reconnect cap,
// multi-reconnect emission, write-error propagation and TLS retry/cap for
// FLV, playlist and asset paths. Python's TLS failures are adapted to the
// Go seams: a RoundTripper injected via Fetcher.plainOverride returning
// TLS-flavoured errors / erroring bodies. (The Python normalize=False
// opt-out has no Go counterpart — PipeFLV always normalizes.)

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

type phase5RTFunc func(*http.Request) (*http.Response, error)

func (f phase5RTFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// phase5ErrReader yields data once, then fails with err.
type phase5ErrReader struct {
	data []byte
	err  error
	done bool
}

func (r *phase5ErrReader) Read(p []byte) (int, error) {
	if !r.done {
		r.done = true
		return copy(p, r.data), nil
	}
	return 0, r.err
}

func phase5Resp(status int, body io.Reader, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	return &http.Response{
		StatusCode:    status,
		Header:        header,
		Body:          io.NopCloser(body),
		ContentLength: -1,
	}
}

func phase5TLSClient(t *testing.T, fn func(req *http.Request, call int32) (*http.Response, error)) (*Fetcher, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	rt := phase5RTFunc(func(req *http.Request) (*http.Response, error) {
		return fn(req, calls.Add(1))
	})
	return newTestFetcher(&http.Client{Transport: rt}), &calls
}

func phase5FLVStream(timestamps ...int64) []byte {
	out := flvHeader()
	for _, ts := range timestamps {
		out = append(out, flvTag(ts, []byte("abc"), 18)...)
	}
	return out
}

func phase5CheckTimestamps(t *testing.T, out []byte, want []int64) {
	t.Helper()
	for i, w := range want {
		if got := tagTimestamp(out, i); got != w {
			t.Fatalf("ts[%d] = %d, want %d (all: %v)", i, got, w, want)
		}
	}
}

// test_preview_splices_large_jump (chunks deliberately broken across tags)
func TestPhase5PipeFLVSplicesLargeJumpSingleResponse(t *testing.T) {
	stream := phase5FLVStream(1000, 5_000_000, 5_000_040)
	srv := newFLVChunkServer(stream[:7], stream[7:20], stream[20:])
	defer srv.Close()

	var out []byte
	var splices []int
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(data []byte) error { out = append(out, data...); return nil },
		nil,
		func(n int) { splices = append(splices, n) },
		false,
	)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	phase5CheckTimestamps(t, out, []int64{1000, 1040, 1080})
	if len(splices) != 1 || splices[0] != 1 {
		t.Errorf("splices = %v, want [1]", splices)
	}
}

func newSrvForFlush(h func(http.ResponseWriter, *http.Request)) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(h))
}

func newFLVChunkServer(chunks ...[]byte) *httptest.Server {
	return newSrvForFlush(func(w http.ResponseWriter, _ *http.Request) {
		fl, _ := w.(http.Flusher)
		for _, c := range chunks {
			_, _ = w.Write(c)
			if fl != nil {
				fl.Flush()
			}
		}
	})
}

// test_preview_passes_non_flv_bytes_through
func TestPhase5PipeFLVNonFLVThrough(t *testing.T) {
	srv := newFLVChunkServer([]byte("not flv "), []byte("at all"))
	defer srv.Close()

	var out []byte
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(data []byte) error { out = append(out, data...); return nil },
		nil, nil, false)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if string(out) != "not flv at all" {
		t.Errorf("out = %q, want passthrough bytes", out)
	}
}

// test_preview_stops_after_repeated_empty_reconnects (cap = 3 attempts)
func TestPhase5PipeFLVEmptyReconnectCap(t *testing.T) {
	var requests atomic.Int32
	srv := newSrvForFlush(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte{})
	})
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func([]byte) error { return nil }, nil, nil, true)
	if err != nil {
		t.Fatalf("PipeFLV(empty reconnects): %v, want nil after cap", err)
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("upstream requests = %d, want 3 (failure cap)", got)
	}
}

// test_preview_emits_tags_from_two_reconnects_in_one_response
func TestPhase5PipeFLVTwoReconnectsOneResponse(t *testing.T) {
	first := phase5FLVStream(0, 40)
	second := phase5FLVStream(500_000, 500_040)
	third := append(phase5FLVStream(1_000_000, 1_000_040), phase5FLVStream(1_500_000, 1_500_040)...)
	bodies := [][]byte{first, second, third}

	var requests atomic.Int32
	srv := newSrvForFlush(func(w http.ResponseWriter, _ *http.Request) {
		n := int(requests.Add(1))
		if n <= len(bodies) {
			_, _ = w.Write(bodies[n-1])
		}
	})
	defer srv.Close()

	var out []byte
	var stopped atomic.Bool
	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func(data []byte) error {
			out = append(out, data...)
			if len(out) >= 13+8*18 {
				stopped.Store(true)
			}
			return nil
		},
		func() bool { return stopped.Load() },
		nil,
		true,
	)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header leaked into output")
	}
	phase5CheckTimestamps(t, out, []int64{0, 40, 80, 120, 160, 200, 240, 280})
	if got := requests.Load(); got != 3 {
		t.Errorf("upstream requests = %d, want 3", got)
	}
}

// test_preview_propagates_any_write_error_without_reconnecting
func TestPhase5PipeFLVWriteErrorNoReconnect(t *testing.T) {
	sentinel := errors.New("browser hung up")
	var requests atomic.Int32
	srv := newSrvForFlush(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write(phase5FLVStream(1000))
	})
	defer srv.Close()

	f := newTestFetcher(srv.Client())
	err := f.PipeFLV(context.Background(), srv.URL+"/live.flv",
		func([]byte) error { return sentinel }, nil, nil, true)
	if !errors.Is(err, sentinel) {
		t.Fatalf("PipeFLV err = %v, want the write error propagated", err)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want 1 (write errors never reconnect)", got)
	}
}

// test_flv_retries_tls_failure_and_keeps_one_continuous_timeline (connect phase)
func TestPhase5PipeFLVTLSConnectRetry(t *testing.T) {
	f, calls := phase5TLSClient(t, func(_ *http.Request, call int32) (*http.Response, error) {
		if call == 1 {
			return nil, &url.Error{Op: "Get", URL: "https://pull.tiktokcdn.com/live.flv", Err: errors.New("tls: handshake failure")}
		}
		return phase5Resp(200, strings.NewReader(string(phase5FLVStream(1000, 1040))), nil), nil
	})
	var out []byte
	var splices []int
	err := f.PipeFLV(context.Background(), "https://pull.tiktokcdn.com/live.flv",
		func(data []byte) error { out = append(out, data...); return nil },
		nil,
		func(n int) { splices = append(splices, n) },
		false, // TLS blips retry even without CDN-EOF reconnect mode
	)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}
	phase5CheckTimestamps(t, out, []int64{1000, 1040})
}

// test_flv_midstream_tls_error_resumes_without_duplicate_bytes
func TestPhase5PipeFLVTLSMidstreamResumes(t *testing.T) {
	first := phase5FLVStream(1000)
	second := phase5FLVStream(2_000_000, 2_000_040)
	f, calls := phase5TLSClient(t, func(_ *http.Request, call int32) (*http.Response, error) {
		if call == 1 {
			return phase5Resp(200, &phase5ErrReader{data: first, err: errors.New("tls: decryption failed or bad record mac")}, nil), nil
		}
		return phase5Resp(200, strings.NewReader(string(second)), nil), nil
	})
	var out []byte
	var splices []int
	err := f.PipeFLV(context.Background(), "https://pull.tiktokcdn.com/live.flv",
		func(data []byte) error { out = append(out, data...); return nil },
		nil,
		func(n int) { splices = append(splices, n) },
		false,
	)
	if err != nil {
		t.Fatalf("PipeFLV: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header in output (duplicate bytes across TLS resume)")
	}
	phase5CheckTimestamps(t, out, []int64{1000, 1040, 1080})
	if len(splices) != 1 || splices[0] != 1 {
		t.Errorf("splices = %v, want [1]", splices)
	}
}

// test_flv_repeated_tls_errors_hit_the_cap (cap = 3 attempts)
func TestPhase5PipeFLVRepeatedTLSCap(t *testing.T) {
	f, calls := phase5TLSClient(t, func(req *http.Request, _ int32) (*http.Response, error) {
		return nil, &url.Error{Op: "Get", URL: req.URL.String(), Err: errors.New("tls: handshake failure")}
	})
	err := f.PipeFLV(context.Background(), "https://pull.tiktokcdn.com/live.flv",
		func([]byte) error { return nil }, nil, nil, false)
	if err == nil {
		t.Fatal("PipeFLV with persistent TLS failures returned nil, want the last error")
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("upstream calls = %d, want 3 (TLS failure cap)", got)
	}
}

// test_client_write_error_is_never_mistaken_for_upstream_tls (FLV path)
func TestPhase5PipeFLVWriteTLSErrorNotRetried(t *testing.T) {
	writeErr := errors.New("tls: client socket closed")
	f, calls := phase5TLSClient(t, func(_ *http.Request, _ int32) (*http.Response, error) {
		return phase5Resp(200, strings.NewReader(string(phase5FLVStream(1000))), nil), nil
	})
	err := f.PipeFLV(context.Background(), "https://pull.tiktokcdn.com/live.flv",
		func([]byte) error { return writeErr }, nil, nil, false)
	if !errors.Is(err, writeErr) {
		t.Fatalf("err = %v, want the write error propagated verbatim", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("upstream calls = %d, want 1 (client write errors never retry)", got)
	}
}

// test_retries_tls_once_then_rewrites_the_playlist
func TestPhase5FetchPlaylistTLSRetry(t *testing.T) {
	f, calls := phase5TLSClient(t, func(_ *http.Request, call int32) (*http.Response, error) {
		if call == 1 {
			return nil, errors.New("tls: handshake failure")
		}
		return phase5Resp(200, strings.NewReader("#EXTM3U\n#EXTINF:1,\nsegment.ts\n"), nil), nil
	})
	text, err := f.FetchPlaylist(context.Background(), "https://pull.tiktokcdn.com/live/index.m3u8", "creator", 0)
	if err != nil {
		t.Fatalf("FetchPlaylist: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}
	if !strings.Contains(text, "/hls/creator/asset?") {
		t.Errorf("playlist not rewritten: %q", text)
	}
}

// test_repeated_tls_errors_hit_the_cap_without_raw_tls_text (playlist path)
func TestPhase5FetchPlaylistRepeatedTLSCapNoRawText(t *testing.T) {
	f, calls := phase5TLSClient(t, func(_ *http.Request, _ int32) (*http.Response, error) {
		return nil, errors.New("secret TLS details")
	})
	_, err := f.FetchPlaylist(context.Background(), "https://pull.tiktokcdn.com/live/index.m3u8", "creator", 0)
	if err == nil {
		t.Fatal("FetchPlaylist with persistent TLS failures succeeded, want error")
	}
	if strings.Contains(err.Error(), "secret TLS details") {
		t.Errorf("raw TLS detail leaked to caller: %q", err.Error())
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("upstream calls = %d, want 3 (cap)", got)
	}
}

// test_retries_tls_connect_failure (asset path)
func TestPhase5PipeAssetTLSConnectRetry(t *testing.T) {
	allowAllForTest(t)
	f, calls := phase5TLSClient(t, func(_ *http.Request, call int32) (*http.Response, error) {
		if call == 1 {
			return nil, errors.New("tls: handshake failure")
		}
		return phase5Resp(200, strings.NewReader("ab"), nil), nil
	})
	var out []byte
	err := f.PipeAsset(context.Background(), "https://pull.tiktokcdn.com/segment.ts",
		func(data []byte) error { out = append(out, data...); return nil }, nil)
	if err != nil {
		t.Fatalf("PipeAsset: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("upstream calls = %d, want 2", got)
	}
	if string(out) != "ab" {
		t.Errorf("written = %q, want %q", out, "ab")
	}
}

// test_midstream_tls_error_does_not_duplicate_segment_bytes (asset path)
func TestPhase5PipeAssetMidstreamDropNoDuplicate(t *testing.T) {
	allowAllForTest(t)
	f, calls := phase5TLSClient(t, func(_ *http.Request, call int32) (*http.Response, error) {
		if call == 1 {
			return phase5Resp(200, &phase5ErrReader{data: []byte("first chunk"), err: errors.New("tls: record layer failure")}, nil), nil
		}
		return phase5Resp(200, strings.NewReader("second copy"), nil), nil
	})
	var out []byte
	err := f.PipeAsset(context.Background(), "https://pull.tiktokcdn.com/segment.ts",
		func(data []byte) error { out = append(out, data...); return nil }, nil)
	if err != nil {
		t.Fatalf("PipeAsset: %v, want nil (mid-stream drop ends cleanly)", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("upstream calls = %d, want 1 (no duplicate retry after bytes)", got)
	}
	if string(out) != "first chunk" {
		t.Errorf("written = %q, want only the first copy", out)
	}
}

// test_write_error_during_emit_still_propagates (asset path)
func TestPhase5PipeAssetWriteErrorPropagates(t *testing.T) {
	allowAllForTest(t)
	sentinel := errors.New("tls: client socket closed")
	f, calls := phase5TLSClient(t, func(_ *http.Request, _ int32) (*http.Response, error) {
		return phase5Resp(200, strings.NewReader("ab"), nil), nil
	})
	err := f.PipeAsset(context.Background(), "https://pull.tiktokcdn.com/segment.ts",
		func([]byte) error { return sentinel }, nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want the write error propagated", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("upstream calls = %d, want 1", got)
	}
}

// test_write_errors_propagate_and_upstream_errors_do_not (asset upstream drop)
func TestPhase5PipeAssetUpstreamDropSwallowed(t *testing.T) {
	allowAllForTest(t)
	f, _ := phase5TLSClient(t, func(_ *http.Request, _ int32) (*http.Response, error) {
		return phase5Resp(200, &phase5ErrReader{data: []byte("aa"), err: errors.New("upstream dropped")}, nil), nil
	})
	var written [][]byte
	err := f.PipeAsset(context.Background(), "https://pull.tiktokcdn.com/a.ts",
		func(data []byte) error { written = append(written, append([]byte(nil), data...)); return nil }, nil)
	if err != nil {
		t.Fatalf("PipeAsset: %v, want upstream errors swallowed", err)
	}
	if len(written) != 1 || string(written[0]) != "aa" {
		t.Errorf("written = %q, want [aa]", written)
	}
}

// test_safe_get_disables_redirects_and_revalidates_each_hop (Go safeGet shape)
type phase5TrackingBody struct {
	io.Reader
	closed atomic.Bool
}

func (b *phase5TrackingBody) Close() error { b.closed.Store(true); return nil }

func TestPhase5SafeGetRedirectToDisallowedRejected(t *testing.T) {
	orig := allowedChecker
	allowedChecker = func(u string) bool { return !strings.Contains(u, "evil.example") }
	t.Cleanup(func() { allowedChecker = orig })

	body := &phase5TrackingBody{Reader: strings.NewReader("")}
	var calls atomic.Int32
	rt := phase5RTFunc(func(_ *http.Request) (*http.Response, error) {
		calls.Add(1)
		hdr := http.Header{}
		hdr.Set("Location", "https://evil.example/secret")
		return &http.Response{StatusCode: 302, Header: hdr, Body: body, ContentLength: -1}, nil
	})
	f := newTestFetcher(&http.Client{Transport: rt})
	_, _, err := f.safeGet(context.Background(), "https://pull.tiktokcdn.com/x", true, nil)
	if !errors.Is(err, errDisallowedRedirect) {
		t.Fatalf("safeGet err = %v, want disallowed-redirect rejection", err)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("upstream calls = %d, want 1 (redirect hop never fetched)", got)
	}
	if !body.closed.Load() {
		t.Error("intermediate redirect response body was not closed")
	}
}

// test_allowed_uses_exact_hosts_and_https + rejects_private_or_mixed_dns_answers
func TestPhase5AllowedExactHostsWithDNSStub(t *testing.T) {
	orig := dnsLookupIPAddr
	defer func() { dnsLookupIPAddr = orig }()
	dnsLookupIPAddr = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	for _, u := range []string{
		"https://pull-hls-f16-va01.tiktokcdn.com/stage/a.ts",
		"https://cdn.tiktok.com/a.flv",
		"https://v16m.byteoversea.com/x",
		"https://tiktokcdn.com/a.flv",
	} {
		if !Allowed(u) {
			t.Errorf("Allowed(%q) = false, want true", u)
		}
	}
	for _, u := range []string{
		"https://tiktokcdn.com.evil.example/x",
		"https://evil-tiktokcdn.com/x",
		"https://tiktok.evil.example/x",
	} {
		if Allowed(u) {
			t.Errorf("Allowed(%q) = true, want false", u)
		}
	}
	// Pure-private and loopback-only answers are refused, like Python.
	for _, answers := range [][]string{{"10.0.0.5"}, {"::1"}, {"127.0.0.1"}} {
		dnsLookupIPAddr = func(context.Context, string) ([]netip.Addr, error) {
			out := make([]netip.Addr, len(answers))
			for i, a := range answers {
				out[i] = netip.MustParseAddr(a)
			}
			return out, nil
		}
		if Allowed("https://pull.tiktokcdn.com/a.ts") {
			t.Errorf("Allowed with answers %v = true, want false", answers)
		}
	}
}
