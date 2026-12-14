package rangefile

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// rangeSize is the Python fixture size: bytes(range(256)) * 40.
const rangeSize = 10240

func fixtureData() []byte {
	data := make([]byte, rangeSize)
	for i := range data {
		data[i] = byte(i % 256)
	}
	return data
}

func writeTempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func serve(rec http.ResponseWriter, method, rangeHeader, path string, size int64, contentType string) error {
	req := httptest.NewRequest(method, "/api/recordings/file", nil)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	return Serve(rec, req, path, size, contentType)
}

// TestResolveRangeTable ports the Range cases from
// tests/test_server_ranges.py (statuses, slices, Content-Range values)
// and pins the remaining branches read directly from
// Handler._serve_file_range in src/gui/webapp/server.py (clamping,
// leading zeroes, suffix edges, zero-size files, unit case-insensitivity).
// Python tests that exercise endpoints outside _serve_file_range
// (metadata, scrub-proxy freshness/build/list, HEAD 404 routing) are
// server-layer concerns and intentionally not ported here; the
// scrub-proxy range/HEAD assertions are covered by the generic Serve
// integration tests below.
func TestResolveRangeTable(t *testing.T) {
	full := Range{Start: 0, End: rangeSize - 1}
	tests := []struct {
		name       string
		header     string
		size       int64
		wantStatus int
		wantStart  int64
		wantEnd    int64 // inclusive; -1 = empty (416 / zero-size 200)
		wantMode   Mode
		wantRange  Range // ParseRange result; zero Range when unsatisfiable
	}{
		// --- Direct ports of tests/test_server_ranges.py ---
		{name: "no header serves full", header: "", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "partial 0-1023", header: "bytes=0-1023", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: 1023,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: 1023, HasEnd: true}},
		{name: "suffix -100", header: "bytes=-100", size: rangeSize,
			wantStatus: 206, wantStart: rangeSize - 100, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: rangeSize - 100, End: rangeSize - 1}},
		{name: "start beyond EOF is 416", header: "bytes=999999-", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "multi-range ignored", header: "bytes=0-9,20-29", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "unknown unit ignored", header: "items=0-9", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "head range 10-19 resolves partial", header: "bytes=10-19", size: rangeSize,
			wantStatus: 206, wantStart: 10, wantEnd: 19,
			wantMode: ModeRange, wantRange: Range{Start: 10, End: 19, HasEnd: true}},
		{name: "scrub proxy range resolves", header: "bytes=100-1123", size: rangeSize,
			wantStatus: 206, wantStart: 100, wantEnd: 1123,
			wantMode: ModeRange, wantRange: Range{Start: 100, End: 1123, HasEnd: true}},

		// --- Branches derived from _serve_file_range source ---
		{name: "open ended", header: "bytes=100-", size: rangeSize,
			wantStatus: 206, wantStart: 100, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 100, End: rangeSize - 1}},
		{name: "open ended from zero is still 206", header: "bytes=0-", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1}},
		{name: "explicit full range is 206", header: "bytes=0-10239", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1, HasEnd: true}},
		{name: "huge end clamps", header: "bytes=0-99999999999999999999999999", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1, HasEnd: true}},
		{name: "end equal to size clamps", header: "bytes=0-10240", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1, HasEnd: true}},
		{name: "huge start is 416 without overflow", header: "bytes=99999999999999999999999999-", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "start equal to size is 416", header: "bytes=10240-", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "last byte open ended", header: "bytes=10239-", size: rangeSize,
			wantStatus: 206, wantStart: rangeSize - 1, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: rangeSize - 1, End: rangeSize - 1}},
		{name: "end before start is 416", header: "bytes=10-9", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "single byte", header: "bytes=5-5", size: rangeSize,
			wantStatus: 206, wantStart: 5, wantEnd: 5,
			wantMode: ModeRange, wantRange: Range{Start: 5, End: 5, HasEnd: true}},
		{name: "suffix zero is 416", header: "bytes=-0", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "suffix all zeroes is 416", header: "bytes=-000", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "suffix equal to size is whole file", header: "bytes=-10240", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1}},
		{name: "suffix larger than size is whole file", header: "bytes=-10241", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1}},
		{name: "huge suffix is whole file without overflow", header: "bytes=-9999999999999999999999999", size: rangeSize,
			wantStatus: 206, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: rangeSize - 1}},
		{name: "both sides empty ignored", header: "bytes=-", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "no dash ignored", header: "bytes=5", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "unit only ignored", header: "bytes=", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "non-digits ignored", header: "bytes=abc-def", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "second dash ignored", header: "bytes=-10-20", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "interior spaces ignored", header: "bytes=10 -19", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "space before equals ignored", header: "bytes =10-19", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "outer whitespace trimmed", header: "  bytes=10-19  ", size: rangeSize,
			wantStatus: 206, wantStart: 10, wantEnd: 19,
			wantMode: ModeRange, wantRange: Range{Start: 10, End: 19, HasEnd: true}},
		{name: "whitespace only ignored", header: "   ", size: rangeSize,
			wantStatus: 200, wantStart: 0, wantEnd: rangeSize - 1,
			wantMode: ModeIgnore, wantRange: full},
		{name: "uppercase unit", header: "BYTES=10-19", size: rangeSize,
			wantStatus: 206, wantStart: 10, wantEnd: 19,
			wantMode: ModeRange, wantRange: Range{Start: 10, End: 19, HasEnd: true}},
		{name: "mixed case unit", header: "Bytes=10-19", size: rangeSize,
			wantStatus: 206, wantStart: 10, wantEnd: 19,
			wantMode: ModeRange, wantRange: Range{Start: 10, End: 19, HasEnd: true}},
		{name: "leading zeroes", header: "bytes=00010-00019", size: rangeSize,
			wantStatus: 206, wantStart: 10, wantEnd: 19,
			wantMode: ModeRange, wantRange: Range{Start: 10, End: 19, HasEnd: true}},
		{name: "leading zeroes huge start is 416", header: "bytes=00099999999999999999999-", size: rangeSize,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "leading zero suffix", header: "bytes=-0100", size: rangeSize,
			wantStatus: 206, wantStart: rangeSize - 100, wantEnd: rangeSize - 1,
			wantMode: ModeRange, wantRange: Range{Start: rangeSize - 100, End: rangeSize - 1}},

		// --- Zero-size file: syntax is checked before the shortcut ---
		{name: "zero size no header", header: "", size: 0,
			wantStatus: 200, wantStart: 0, wantEnd: -1,
			wantMode: ModeIgnore, wantRange: Range{Start: 0, End: -1}},
		{name: "zero size valid range is 416", header: "bytes=0-0", size: 0,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "zero size suffix is 416", header: "bytes=-1", size: 0,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "zero size open ended is 416", header: "bytes=0-", size: 0,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "zero size empty sides ignored", header: "bytes=-", size: 0,
			wantStatus: 200, wantStart: 0, wantEnd: -1,
			wantMode: ModeIgnore, wantRange: Range{Start: 0, End: -1}},
		{name: "zero size unknown unit ignored", header: "items=0-9", size: 0,
			wantStatus: 200, wantStart: 0, wantEnd: -1,
			wantMode: ModeIgnore, wantRange: Range{Start: 0, End: -1}},

		// --- One-byte file boundaries ---
		{name: "one byte suffix", header: "bytes=-1", size: 1,
			wantStatus: 206, wantStart: 0, wantEnd: 0,
			wantMode: ModeRange, wantRange: Range{Start: 0, End: 0}},
		{name: "one byte at size is 416", header: "bytes=1-", size: 1,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},

		// --- Go-only defensive clamp (Python sizes come from stat) ---
		{name: "negative size treated as zero", header: "bytes=0-0", size: -5,
			wantStatus: 416, wantStart: 0, wantEnd: -1,
			wantMode: ModeUnsatisfiable, wantRange: Range{}},
		{name: "negative size no header", header: "", size: -5,
			wantStatus: 200, wantStart: 0, wantEnd: -1,
			wantMode: ModeIgnore, wantRange: Range{Start: 0, End: -1}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, start, end := ResolveRange(tc.header, tc.size)
			if status != tc.wantStatus || start != tc.wantStart || end != tc.wantEnd {
				t.Errorf("ResolveRange(%q, %d) = (%d, %d, %d), want (%d, %d, %d)",
					tc.header, tc.size, status, start, end,
					tc.wantStatus, tc.wantStart, tc.wantEnd)
			}
			rng, mode := ParseRange(tc.header, tc.size)
			if mode != tc.wantMode || rng != tc.wantRange {
				t.Errorf("ParseRange(%q, %d) = (%+v, %s), want (%+v, %s)",
					tc.header, tc.size, rng, mode, tc.wantRange, tc.wantMode)
			}
		})
	}
}

func TestRangeLen(t *testing.T) {
	tests := []struct {
		rng  Range
		want int64
	}{
		{Range{Start: 0, End: 9}, 10},
		{Range{Start: 5, End: 5}, 1},
		{Range{Start: 0, End: -1}, 0},
		{Range{}, 1}, // zero Range is [0,0]; only meaningful with ModeRange
	}
	for _, tc := range tests {
		if got := tc.rng.Len(); got != tc.want {
			t.Errorf("%+v.Len() = %d, want %d", tc.rng, got, tc.want)
		}
	}
}

func checkHeaders(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantContentType, wantContentLength, wantContentRange string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Errorf("status = %d, want %d", rec.Code, wantStatus)
	}
	h := rec.Header()
	if got := h.Get("Content-Type"); got != wantContentType {
		t.Errorf("Content-Type = %q, want %q", got, wantContentType)
	}
	if got := h.Get("Content-Length"); got != wantContentLength {
		t.Errorf("Content-Length = %q, want %q", got, wantContentLength)
	}
	if got := h.Get("Content-Range"); got != wantContentRange {
		t.Errorf("Content-Range = %q, want %q", got, wantContentRange)
	}
}

func TestServeFullGet(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	// Mirrors test_full_get_does_not_load_whole_file_into_memory:
	// 200, full length, Accept-Ranges: bytes.
	if err := serve(rec, http.MethodGet, "", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 200, "video/mp4", strconv.Itoa(len(data)), "")
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Errorf("body mismatch: got %d bytes, want %d bytes of fixture data", rec.Body.Len(), len(data))
	}
}

func TestServePartialRange(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	// Mirrors test_partial_range_returns_206.
	if err := serve(rec, http.MethodGet, "bytes=0-1023", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 206, "video/mp4", "1024", fmt.Sprintf("bytes 0-1023/%d", len(data)))
	if !bytes.Equal(rec.Body.Bytes(), data[:1024]) {
		t.Errorf("body = %d bytes / first bytes %v, want data[:1024]", rec.Body.Len(), rec.Body.Bytes()[:4])
	}
}

func TestServeSuffixRange(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	// Mirrors test_suffix_range.
	if err := serve(rec, http.MethodGet, "bytes=-100", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	wantRange := fmt.Sprintf("bytes %d-%d/%d", len(data)-100, len(data)-1, len(data))
	checkHeaders(t, rec, 206, "video/mp4", "100", wantRange)
	if !bytes.Equal(rec.Body.Bytes(), data[len(data)-100:]) {
		t.Errorf("body is not the last 100 bytes of the file")
	}
}

func TestServeOpenEndedRange(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "bytes=100-", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	wantRange := fmt.Sprintf("bytes 100-%d/%d", len(data)-1, len(data))
	checkHeaders(t, rec, 206, "video/mp4", strconv.Itoa(len(data)-100), wantRange)
	if !bytes.Equal(rec.Body.Bytes(), data[100:]) {
		t.Errorf("body is not data[100:]")
	}
}

func TestServeUnsatisfiable(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	// Mirrors test_invalid_range_returns_416.
	if err := serve(rec, http.MethodGet, "bytes=999999-", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 416, "application/json", strconv.Itoa(len(rangeErrorBody)),
		fmt.Sprintf("bytes */%d", len(data)))
	if got := rec.Header().Get("Accept-Ranges"); got != "" {
		t.Errorf("416 must not carry Accept-Ranges, got %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if rec.Body.String() != rangeErrorBody {
		t.Errorf("body = %q, want %q", rec.Body.String(), rangeErrorBody)
	}
}

func TestServeInvalidAndMultiRangeServeFull(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	// Mirrors test_multi_range_is_ignored_and_serves_full_file and
	// test_unknown_unit_is_ignored_and_serves_full_file.
	for _, header := range []string{"bytes=0-9,20-29", "items=0-9", "bytes=-", "garbage"} {
		rec := httptest.NewRecorder()
		if err := serve(rec, http.MethodGet, header, path, int64(len(data)), "video/mp4"); err != nil {
			t.Fatal(err)
		}
		checkHeaders(t, rec, 200, "video/mp4", strconv.Itoa(len(data)), "")
		if !bytes.Equal(rec.Body.Bytes(), data) {
			t.Errorf("Range %q: body is not the full file", header)
		}
	}
}

func TestServeHead(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)

	// Mirrors test_head_reports_size_without_body.
	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodHead, "", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 200, "video/mp4", strconv.Itoa(len(data)), "")
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD body = %d bytes, want 0", rec.Body.Len())
	}

	// Mirrors test_head_honours_range_without_body.
	rec = httptest.NewRecorder()
	if err := serve(rec, http.MethodHead, "bytes=10-19", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 206, "video/mp4", "10", fmt.Sprintf("bytes 10-19/%d", len(data)))
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD range body = %d bytes, want 0", rec.Body.Len())
	}

	// HEAD on an unsatisfiable range: 416 headers, Content-Length of the
	// (suppressed) error body, no body -- Python _send_range_error.
	rec = httptest.NewRecorder()
	if err := serve(rec, http.MethodHead, "bytes=999999-", path, int64(len(data)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 416, "application/json", strconv.Itoa(len(rangeErrorBody)),
		fmt.Sprintf("bytes */%d", len(data)))
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD 416 body = %d bytes, want 0", rec.Body.Len())
	}
}

func TestServeScrubProxyStyle(t *testing.T) {
	// Mirrors test_scrub_proxy_serves_ranges_and_head: the proxy is just
	// another file through the same _serve_file_range code path.
	payload := bytes.Repeat([]byte("proxy-bytes"), 500)
	path := writeTempFile(t, "rec.scrub.mp4", payload)

	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "bytes=100-1123", path, int64(len(payload)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 206, "video/mp4", "1024",
		fmt.Sprintf("bytes 100-1123/%d", len(payload)))
	if !bytes.Equal(rec.Body.Bytes(), payload[100:1124]) {
		t.Errorf("body is not payload[100:1124]")
	}

	rec = httptest.NewRecorder()
	if err := serve(rec, http.MethodHead, "", path, int64(len(payload)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 200, "video/mp4", strconv.Itoa(len(payload)), "")
	if rec.Body.Len() != 0 {
		t.Errorf("HEAD body = %d bytes, want 0", rec.Body.Len())
	}
}

func TestServeZeroSizeFile(t *testing.T) {
	path := writeTempFile(t, "empty.mp4", nil)

	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "", path, 0, "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 200, "video/mp4", "0", "")
	if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Errorf("Accept-Ranges = %q, want bytes", got)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("zero-size body = %d bytes, want 0", rec.Body.Len())
	}

	rec = httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "bytes=0-0", path, 0, "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 416, "application/json", strconv.Itoa(len(rangeErrorBody)), "bytes */0")
	if rec.Body.String() != rangeErrorBody {
		t.Errorf("body = %q, want %q", rec.Body.String(), rangeErrorBody)
	}
}

func TestServeMissingFileReturnsErrorBeforeHeaders(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist.mp4")
	rec := httptest.NewRecorder()
	err := serve(rec, http.MethodGet, "", missing, rangeSize, "video/mp4")
	if err == nil {
		t.Fatal("Serve on missing file returned nil error")
	}
	if rec.Body.Len() != 0 {
		t.Errorf("body = %d bytes, want nothing written before headers", rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Errorf("Content-Length header leaked before open error: %q", got)
	}

	// Parity with Python: HEAD returns headers before any open, so a file
	// deleted between the caller's stat and Serve still answers 200.
	rec = httptest.NewRecorder()
	if err := serve(rec, http.MethodHead, "", missing, rangeSize, "video/mp4"); err != nil {
		t.Fatalf("HEAD must not open the file: %v", err)
	}
	checkHeaders(t, rec, 200, "video/mp4", strconv.Itoa(rangeSize), "")
}

func TestServeEmptyContentTypeDefaults(t *testing.T) {
	data := fixtureData()
	path := writeTempFile(t, "rec.mp4", data)
	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "", path, int64(len(data)), ""); err != nil {
		t.Fatal(err)
	}
	if got := rec.Header().Get("Content-Type"); got != "video/mp4" {
		t.Errorf("default Content-Type = %q, want video/mp4", got)
	}
}

// sizeWriter records each Write call's size, mirroring the SizeWriter in
// Python's test_file_stream_uses_large_blocks.
type sizeWriter struct {
	header http.Header
	code   int
	sizes  []int
}

func (w *sizeWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *sizeWriter) WriteHeader(code int) { w.code = code }

func (w *sizeWriter) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	return len(p), nil
}

func TestServeStreamsInLargeBlocks(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 700*1024)
	path := writeTempFile(t, "chunks.mp4", payload)
	w := &sizeWriter{}
	if err := serve(w, http.MethodGet, "", path, int64(len(payload)), "video/mp4"); err != nil {
		t.Fatal(err)
	}
	if w.code != 200 {
		t.Fatalf("status = %d, want 200", w.code)
	}
	max := 0
	total := 0
	for _, s := range w.sizes {
		total += s
		if s > max {
			max = s
		}
	}
	// Python: max(writer.sizes) > 64 * 1024; Go additionally caps each
	// write at StreamChunkSize.
	if max <= 64*1024 {
		t.Errorf("max write = %d bytes, want > %d (slow drives must not throttle playback)", max, 64*1024)
	}
	if max > StreamChunkSize {
		t.Errorf("max write = %d bytes, want <= StreamChunkSize %d", max, StreamChunkSize)
	}
	if total != len(payload) {
		t.Errorf("streamed %d bytes, want %d", total, len(payload))
	}
}

func TestServeTruncatedFileShortBody(t *testing.T) {
	// Mirrors test_truncated_file_marks_connection_for_close: the caller
	// statted 200 bytes but the file now holds 100. Python writes the 100
	// bytes and flags the connection for close; Go Serve writes the short
	// body and returns nil (headers already sent; net/http closes a real
	// connection whose Content-Length is not met).
	path := writeTempFile(t, "truncated.mp4", bytes.Repeat([]byte("x"), 100))
	rec := httptest.NewRecorder()
	if err := serve(rec, http.MethodGet, "bytes=0-199", path, 200, "video/mp4"); err != nil {
		t.Fatal(err)
	}
	checkHeaders(t, rec, 206, "video/mp4", "200", "bytes 0-199/200")
	if rec.Body.Len() != 100 {
		t.Errorf("body = %d bytes, want the 100 bytes actually on disk", rec.Body.Len())
	}
}

// brokenWriter mirrors Python's BrokenWriter: every Write fails.
type brokenWriter struct {
	header http.Header
	code   int
}

func (w *brokenWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *brokenWriter) WriteHeader(code int) { w.code = code }

func (w *brokenWriter) Write([]byte) (int, error) {
	return 0, errors.New("client gone")
}

func TestServeWriteFailureIsSwallowed(t *testing.T) {
	// Mirrors test_write_failure_marks_connection_for_close: Python flags
	// the connection for close; Go Serve must not panic and returns nil
	// because headers are already sent (the caller cannot act on it).
	path := writeTempFile(t, "writefail.mp4", bytes.Repeat([]byte("x"), 100))
	w := &brokenWriter{}
	if err := serve(w, http.MethodGet, "", path, 100, "video/mp4"); err != nil {
		t.Fatalf("post-header write failure must be swallowed, got %v", err)
	}
	if w.code != 200 {
		t.Errorf("status = %d, want 200 (headers sent before the failure)", w.code)
	}
}
