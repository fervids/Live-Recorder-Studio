package tiktok

// Phase 5 ports from tests/test_bugfixes.py (safe_level, non-numeric
// quality), tests/test_hunt_core.py (list-data payload), tests/test_fix_core.py
// (redirect gate), tests/test_tiktok_api.py (timeout normalisation, download
// TLS retry behaviour, retry-disabled raw response).
//
// NOTE on seams: ResolveStream/GetRoomIDFromUser/GetUserFromRoomID drive a
// concrete *httpclient.Client against hardcoded TikTok hosts, and API.sleep
// is a real sleep — the Python fake-client 4003110 branches and the
// persistent-403 _get_browser retry therefore have no Go seam and are NOT
// ported here (see the phase report). The pieces below drive the pure
// helpers and the loopback-reachable download/browser paths.

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/fingerprint"
	"github.com/fervids/Live-Recorder-Studio/internal/httpclient"
	"github.com/fervids/Live-Recorder-Studio/internal/pacing"
)

// test_non_numeric_quality_level_does_not_break_sorting (_safe_level part)
func TestPhase5SafeLevelTable(t *testing.T) {
	if got := safeLevel("bad"); got != 0 {
		t.Errorf("safeLevel(bad) = %d, want 0", got)
	}
	if got := safeLevel("3"); got != 3 {
		t.Errorf("safeLevel(3) = %d, want 3", got)
	}
	if got := safeLevel(float64(2)); got != 2 {
		t.Errorf("safeLevel(2.0) = %d, want 2", got)
	}
}

// test_non_numeric_quality_level_does_not_break_sorting (parse part)
func TestPhase5ParseRoomStreamsNonNumericLevel(t *testing.T) {
	payload := map[string]any{
		"data": map[string]any{
			"stream_url": map[string]any{
				"flv_pull_url": map[string]any{"FULL_HD1": "https://cdn/a.flv"},
				"live_core_sdk_data": map[string]any{
					"pull_data": map[string]any{
						"stream_data": `{"data":{"origin":{"main":{"flv":"https://cdn/b.flv"}}}}`,
						"options": map[string]any{
							"qualities": []any{map[string]any{"sdk_key": "origin", "level": "high", "name": "Original"}},
						},
					},
				},
			},
		},
	}
	streams := ParseRoomStreams(payload)
	found := false
	for _, s := range streams {
		if s.URL == "https://cdn/a.flv" {
			found = true
		}
	}
	if !found {
		t.Errorf("streams = %+v, want the FULL_HD1 flv survives a non-numeric sdk level", streams)
	}
}

// test_resolve_stream_with_list_data_is_offline (parse-level port: list data
// yields no streams, which is exactly what makes ResolveStream report offline)
func TestPhase5ParseRoomStreamsListData(t *testing.T) {
	payload := map[string]any{
		"status_code": float64(0),
		"data":        []any{"unexpected-list"},
	}
	if got := ParseRoomStreams(payload); len(got) != 0 {
		t.Errorf("ParseRoomStreams(list data) = %+v, want empty (offline)", got)
	}
}

// test_fix_core redirect-gate classification (redirectIsGate level):
// benign TikTok redirects are not country blocks; login/challenge segments are.
func TestPhase5RedirectIsGateTable(t *testing.T) {
	gates := []string{
		"https://www.tiktok.com/login?next=/@x/live",
		"https://www.tiktok.com/passport/login/",
		"https://www.tiktok.com/@x/live?challenge=1",
		"https://www.tiktok.com/region/restricted",
	}
	for _, u := range gates {
		if !redirectIsGate(u) {
			t.Errorf("redirectIsGate(%q) = false, want true (gate)", u)
		}
	}
	benign := []string{
		"https://www.tiktok.com/@creator/live",
		"https://www.tiktok.com/@creator",
		"https://webcast.tiktok.com/webcast/room/info/?aid=1988",
	}
	for _, u := range benign {
		if redirectIsGate(u) {
			t.Errorf("redirectIsGate(%q) = true, want false (benign)", u)
		}
	}
}

func TestPhase5ValidTikTokURLTable(t *testing.T) {
	valid := []string{
		"https://www.tiktok.com/@creator/live",
		"https://tiktok.com/@creator/live",
		"https://sub.tiktok.com:443/@creator/live",
	}
	for _, u := range valid {
		if !validTikTokURL(u) {
			t.Errorf("validTikTokURL(%q) = false, want true", u)
		}
	}
	invalid := []string{
		"https://tiktok.com.evil.example/@x/live",
		"https://www.tiktok.com:8443/@x/live",
		"https://user:pass@www.tiktok.com/@x/live",
		"ftp://www.tiktok.com/@x/live",
		"https://127.0.0.1/@x/live",
		"not a url",
	}
	for _, u := range invalid {
		if validTikTokURL(u) {
			t.Errorf("validTikTokURL(%q) = true, want false", u)
		}
	}
}

func TestPhase5RoomCheckIsUnknownTable(t *testing.T) {
	if !RoomCheckIsUnknown(&RateLimitedError{Msg: "waf", Status: 403}) {
		t.Error("RateLimitedError must be unknown")
	}
	if RoomCheckIsUnknown(context.Canceled) {
		t.Error("context.Canceled must NOT be unknown")
	}
	if !RoomCheckIsUnknown(&url.Error{Op: "Get", URL: "https://x", Err: errors.New("connection reset by peer")}) {
		t.Error("transport url.Error must be unknown")
	}
	if !RoomCheckIsUnknown(&decodeError{err: errors.New("bad json")}) {
		t.Error("decode error must be unknown")
	}
	if RoomCheckIsUnknown(nil) {
		t.Error("nil must not be unknown")
	}
}

// test_invalid_timeout_falls_back_to_safe_defaults +
// test_larger_configured_timeout_is_used_for_streaming (Go single-float form)
func TestPhase5TimeoutNormalisation(t *testing.T) {
	cases := []struct {
		name          string
		timeout       float64
		connect, read float64
		streamRead    float64
	}{
		{"zero defaults", 0, 10, 30, 30},
		{"negative defaults", -5, 10, 30, 30},
		{"nan defaults", math.NaN(), 10, 30, 30},
		{"larger configured", 45, 45, 45, 45},
		{"small configured keeps stream floor", 2, 2, 2, 30},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := NewAPI(Options{DefaultTimeoutS: tc.timeout})
			defer api.Close()
			if api.connectS != tc.connect || api.readS != tc.read {
				t.Errorf("timeout %v: connect/read = %v/%v, want %v/%v", tc.timeout, api.connectS, api.readS, tc.connect, tc.read)
			}
			if api.streamReadS != tc.streamRead {
				t.Errorf("timeout %v: streamRead = %v, want %v", tc.timeout, api.streamReadS, tc.streamRead)
			}
		})
	}
}

// Download TLS-recovery ports driven over loopback hijacked connections
// (test_tls_failure_before_first_byte_is_retried_without_duplication,
// test_clean_reraise_after_cap_without_extra_requests,
// test_mid_stream_failure_is_not_retried).

func phase5HijackClose(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	hj, ok := w.(http.Hijacker)
	if !ok {
		t.Skip("response writer cannot hijack")
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		t.Fatalf("hijack: %v", err)
	}
	_ = conn.Close()
}

func phase5TestAPI(t *testing.T) *API {
	t.Helper()
	profile := fingerprint.NewProfile("136", "en-US", "", false, "auto", phase5Device())
	shared := httpclient.NewClient("", nil, phase5Device(), profile, pacing.NewDefaultPacer(), 10, 30)
	api := NewAPI(Options{SharedClient: shared, Profile: profile})
	t.Cleanup(func() { api.Close(); shared.Close() })
	return api
}

func phase5Device() string { return "12345678901234567890" }

func TestPhase5DownloadTLSFailureBeforeFirstByteRetried(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			phase5HijackClose(t, w) // drops before any response byte
			return
		}
		_, _ = io.WriteString(w, "ab")
	}))
	defer srv.Close()

	api := phase5TestAPI(t)
	var chunks [][]byte
	err := api.DownloadLiveStream(context.Background(), srv.URL+"/live.flv",
		func(data []byte) bool { chunks = append(chunks, append([]byte(nil), data...)); return true })
	if err != nil {
		t.Fatalf("DownloadLiveStream: %v, want retry-then-success", err)
	}
	if got := requests.Load(); got != 2 {
		t.Errorf("upstream requests = %d, want 2 (one pre-byte TLS retry)", got)
	}
	joined := ""
	for _, c := range chunks {
		joined += string(c)
	}
	if joined != "ab" {
		t.Errorf("chunks = %q, want ab without duplication", joined)
	}
}

func TestPhase5DownloadMidStreamFailureNotRetried(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Skip("cannot hijack")
		}
		conn, bufrw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		// Promise 100 bytes, deliver 1, then drop: mid-stream failure.
		_, _ = bufrw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\nConnection: close\r\n\r\na")
		_ = bufrw.Flush()
	}))
	defer srv.Close()

	api := phase5TestAPI(t)
	var chunks [][]byte
	err := api.DownloadLiveStream(context.Background(), srv.URL+"/live.flv",
		func(data []byte) bool { chunks = append(chunks, append([]byte(nil), data...)); return true })
	if err == nil {
		t.Fatal("mid-stream drop returned nil error, want the read error")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("upstream requests = %d, want 1 (mid-stream failures are not retried)", got)
	}
	joined := ""
	for _, c := range chunks {
		joined += string(c)
	}
	if joined != "a" {
		t.Errorf("chunks = %q, want just the delivered byte", joined)
	}
}

func TestPhase5DownloadRepeatedFailureCap(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		phase5HijackClose(t, w)
	}))
	defer srv.Close()

	api := phase5TestAPI(t)
	err := api.DownloadLiveStream(context.Background(), srv.URL+"/live.flv",
		func([]byte) bool { return true })
	if err == nil {
		t.Fatal("persistent pre-byte failures returned nil, want the last error after the cap")
	}
	if got := requests.Load(); got != 3 {
		t.Errorf("upstream requests = %d, want 3 (1 + 2 retries, then cap)", got)
	}
}

// test_retry_disabled_callers_still_receive_the_raw_response
func TestPhase5GetBrowserRetryDisabledReturnsRaw403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "gate")
	}))
	defer srv.Close()

	api := phase5TestAPI(t)
	resp, err := api.getBrowser(context.Background(), srv.URL+"/@user/live", fingerprint.KindXHR, "", nil, true, false)
	if err != nil {
		t.Fatalf("getBrowser(retry=false): %v, want the raw response", err)
	}
	if resp.Status != 403 || resp.Text() != "gate" {
		t.Errorf("resp = %d %q, want raw 403 gate body", resp.Status, resp.Text())
	}
}

// test_download_carries_the_browser_media_header_set (loopback observation)
func TestPhase5DownloadCarriesMediaHeaders(t *testing.T) {
	var gotUA, gotDest, gotMode, gotSite, gotRef string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotDest = r.Header.Get("Sec-Fetch-Dest")
		gotMode = r.Header.Get("Sec-Fetch-Mode")
		gotSite = r.Header.Get("Sec-Fetch-Site")
		gotRef = r.Header.Get("Referer")
		_, _ = io.WriteString(w, "chunk")
	}))
	defer srv.Close()

	api := phase5TestAPI(t)
	var chunks [][]byte
	err := api.DownloadLiveStream(context.Background(), srv.URL+"/x.flv",
		func(data []byte) bool { chunks = append(chunks, data); return true })
	if err != nil {
		t.Fatalf("DownloadLiveStream: %v", err)
	}
	if len(chunks) == 0 || string(chunks[0]) != "chunk" {
		t.Fatalf("chunks = %q, want the streamed chunk", chunks)
	}
	if strings.Contains(strings.ToLower(gotUA), "python-requests") || !strings.Contains(strings.ToLower(gotUA), "chrome") {
		t.Errorf("User-Agent = %q, want a Chrome identity UA", gotUA)
	}
	if gotDest != "video" || gotMode != "no-cors" {
		t.Errorf("media fetch metadata dest/mode = %q/%q, want video/no-cors", gotDest, gotMode)
	}
	if gotSite != "cross-site" && gotSite != "same-site" {
		t.Errorf("sec-fetch-site = %q, want cross-site or same-site", gotSite)
	}
	if gotRef != "https://www.tiktok.com/" {
		t.Errorf("referer = %q, want the tiktok origin root", gotRef)
	}
}
