// Package rangefile serves a single file with the byte-range semantics of
// the Python Handler._serve_file_range / _send_range_error in
// src/gui/webapp/server.py (Phase 3 of the Python→Go port).
//
// The port is hand-rolled instead of using net/http.ServeContent because
// ServeContent diverges from the Python in observable ways: it answers
// multi-range requests with multipart/byteranges (Python ignores them and
// serves the full body), it rejects some headers Python accepts on
// size-0 files (and vice versa), and it emits different 416 headers/body.
// Mirroring the Python exactly keeps browser scrubbing behaviour and the
// tests/test_server_ranges.py contract unchanged.
//
// Python→Go outcome mapping (see ResolveRange/ParseRange):
//
//	Range header / size                              Python            Go
//	------------------------------------------------ ---------------   ------------
//	absent, empty, unknown unit, malformed syntax,   200 full body     ModeIgnore
//	multi-range (contains ','), "bytes=-" ... ,          (no Content-Range)
//	but syntactically valid (below), satisfiable     206 + slice       ModeRange
//	syntactically valid but unsatisfiable            416               ModeUnsatisfiable
//	  (start >= size, end < start, suffix == 0,
//	   any syntactically valid range on size == 0)
//
// Syntax is checked before the empty-file shortcut, exactly as in Python:
// on a zero-size file a syntactically valid range ("bytes=0-0",
// "bytes=-1", "bytes=999999-") is 416, while an invalid/absent one is a
// 200 with Content-Length 0. "bytes=-" (both sides empty) is not
// syntactically valid on any size and is ignored.
//
// Deliberate divergences from the Python (unreachable or caller-owned):
//
//   - Negative size: Python stats a real file (size >= 0) before calling;
//     its size < 0 paths (digit-compare raising ValueError, caught as a
//     full-body 200) are unreachable. Go clamps size < 0 to 0.
//   - The Python _origin_headers() merge (Vary: Origin /
//     Access-Control-Allow-Origin) is not reproduced: CORS policy belongs
//     to the server layer, which can wrap the ResponseWriter. Everything
//     _serve_file_range itself sets -- Content-Type, Accept-Ranges: bytes,
//     Cache-Control: no-store, Content-Length, Content-Range -- is set.
//   - Python's share-delete open + stream registry (delete a recording
//     mid-stream) and TCP_NODELAY/timeout juggling have no Go equivalent
//     here; the caller/server owns connection lifecycle. Truncation and
//     write failures after headers are sent are swallowed (Python marks
//     close_connection; a Go handler that already sent a mismatched
//     Content-Length gets its connection closed by net/http anyway).
package rangefile

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
)

// StreamChunkSize mirrors Python _FILE_STREAM_CHUNK: file bodies are
// streamed (never loaded whole) in blocks of this size so slow drives do
// not throttle playback with small reads.
const StreamChunkSize = 256 * 1024

// rangeErrorBody mirrors _send_range_error's body byte-for-byte, including
// the space after the colon produced by Python's json.dumps defaults.
const rangeErrorBody = `{"error": "Invalid Range"}`

// Mode is the outcome of ParseRange, mapping 1:1 onto the Python branches
// in _serve_file_range.
type Mode int

const (
	// ModeIgnore means serve the full representation with 200 and no
	// Content-Range: no Range header, unknown unit, malformed syntax,
	// or a multi-range request (RFC 9110 permits ignoring Range).
	ModeIgnore Mode = iota
	// ModeRange means serve the resolved inclusive byte slice with 206.
	ModeRange
	// ModeUnsatisfiable means the range is syntactically valid but cannot
	// be satisfied: serve 416 with "Content-Range: bytes */<size>".
	ModeUnsatisfiable
)

// String returns a short diagnostic name for the mode.
func (m Mode) String() string {
	switch m {
	case ModeIgnore:
		return "ignore"
	case ModeRange:
		return "range"
	case ModeUnsatisfiable:
		return "unsatisfiable"
	default:
		return "unknown"
	}
}

// Range is a resolved, inclusive byte slice [Start, End] of a file.
// End is always the resolved (clamped) end when Mode is ModeRange or
// ModeIgnore with size > 0; it is -1 only for the empty full range of a
// zero-size file. HasEnd records whether the client supplied an explicit
// end ("bytes=5-9"); it is false for open-ended ("bytes=5-") and suffix
// ("bytes=-9") ranges and for ignored headers.
type Range struct {
	Start  int64
	End    int64 // inclusive
	HasEnd bool
}

// Len returns the number of bytes in the range, or 0 for an empty range
// (e.g. Start=0, End=-1 on a zero-size Ignore).
func (r Range) Len() int64 {
	if r.End < r.Start {
		return 0
	}
	return r.End - r.Start + 1
}

// ParseRange resolves a Range header against a file size using the exact
// rules of Python's _serve_file_range:
//
//   - The header is whitespace-trimmed, then must full-match
//     "bytes=<digits>-<digits>" with a case-insensitive unit and ASCII
//     digits only (Python: re.fullmatch with IGNORECASE on [0-9]*).
//     Anything else -- unknown unit, spaces inside, a second '-', a comma
//     (multi-range) -- is ModeIgnore.
//   - At least one side must be non-empty ("bytes=-" is ModeIgnore).
//   - Numeric comparisons use digit-string comparison (never int() on an
//     unbounded string), so arbitrarily long digit strings cannot
//     overflow: a huge start is unsatisfiable, a huge end/suffix clamps.
//   - first >= size -> unsatisfiable; end < start -> unsatisfiable;
//     suffix == 0 -> unsatisfiable; suffix >= size -> whole file;
//     end >= size is clamped to size-1.
//   - size == 0: any syntactically valid range -> ModeUnsatisfiable,
//     anything else -> ModeIgnore (Range{0, -1}).
//
// The returned Range is the full [0, size-1] for ModeIgnore (size > 0),
// the resolved slice for ModeRange, and the zero Range for
// ModeUnsatisfiable (callers must not use it in that case).
func ParseRange(header string, size int64) (Range, Mode) {
	if size < 0 {
		size = 0 // defensive; Python sizes come from stat() and are >= 0
	}
	first, last, matched := parseRangeSyntax(header)
	syntacticallyValid := matched && (first != "" || last != "")

	if size == 0 {
		if syntacticallyValid {
			return Range{}, ModeUnsatisfiable
		}
		return Range{Start: 0, End: -1}, ModeIgnore
	}

	full := Range{Start: 0, End: size - 1}
	if !syntacticallyValid {
		return full, ModeIgnore
	}

	if first != "" {
		if digitStringCompare(first, size) >= 0 {
			return Range{}, ModeUnsatisfiable
		}
		start := parseDigitString(first)
		end := size - 1
		hasEnd := last != ""
		if hasEnd {
			if digitStringCompare(last, start) < 0 {
				return Range{}, ModeUnsatisfiable
			}
			if digitStringCompare(last, size-1) >= 0 {
				end = size - 1 // huge and ordinary large ends clamp
			} else {
				end = parseDigitString(last)
			}
		}
		// Python re-checks these after computing the slice (the last one
		// duplicates the check above); kept so the port stays line-faithful.
		if start >= size || start > end {
			return Range{}, ModeUnsatisfiable
		}
		if hasEnd && digitStringCompare(last, start) < 0 {
			return Range{}, ModeUnsatisfiable
		}
		return Range{Start: start, End: end, HasEnd: hasEnd}, ModeRange
	}

	// Suffix range: last is guaranteed non-empty (syntacticallyValid and
	// first is empty).
	if digitStringCompare(last, 0) == 0 {
		return Range{}, ModeUnsatisfiable
	}
	var start int64
	if digitStringCompare(last, size) >= 0 {
		start = 0
	} else {
		count := parseDigitString(last)
		start = size - count
		if start < 0 {
			start = 0 // Python: max(0, size - count)
		}
	}
	end := size - 1
	if start >= size || start > end {
		return Range{}, ModeUnsatisfiable
	}
	return Range{Start: start, End: end}, ModeRange
}

// ResolveRange maps a Range header directly to the HTTP outcome for table
// tests and simple callers: status is 200 (full), 206 (slice) or 416
// (unsatisfiable); [start, end] is the inclusive byte slice to serve.
// For 416, and for a 200 on a zero-size file, end is -1 (empty slice).
func ResolveRange(header string, size int64) (status int, start, end int64) {
	rng, mode := ParseRange(header, size)
	switch mode {
	case ModeUnsatisfiable:
		return http.StatusRequestedRangeNotSatisfiable, 0, -1
	case ModeRange:
		return http.StatusPartialContent, rng.Start, rng.End
	default: // ModeIgnore
		return http.StatusOK, rng.Start, rng.End
	}
}

// Serve writes path (of the given size, as previously statted by the
// caller -- the Python caller stats before calling _serve_file_range) to w
// with Python-identical headers and status:
//
//   - 200 full / 206 slice: Content-Type (contentType, defaulting to
//     "video/mp4" when empty, mirroring the Python call sites' fallback),
//     Accept-Ranges: bytes, Cache-Control: no-store, Content-Length, and
//     for 206 only, Content-Range: bytes <start>-<end>/<size>.
//   - 416: Content-Type: application/json, Content-Length of the error
//     body, Content-Range: bytes */<size>, Cache-Control: no-store, and
//     the JSON body {"error": "Invalid Range"} (no Accept-Ranges),
//     mirroring _send_range_error.
//
// HEAD requests (r.Method == http.MethodHead) produce headers only, with
// Content-Length still describing the would-be body, exactly like Python.
//
// Error contract: Serve returns a non-nil error only when the file cannot
// be opened before any headers are written (the GET path with a non-zero
// body); in that case nothing has been written to w and the caller may
// send its own error response. Like Python (which returns before opening
// for HEAD, 416 and zero-size responses), those paths never open the file.
// Failures after headers are sent -- a truncated file or a dead client --
// are swallowed and Serve returns nil, mirroring Python's
// close-the-connection handling.
func Serve(w http.ResponseWriter, r *http.Request, path string, size int64, contentType string) error {
	if size < 0 {
		size = 0 // defensive; see ParseRange
	}
	if contentType == "" {
		contentType = "video/mp4"
	}
	rng, mode := ParseRange(r.Header.Get("Range"), size)

	if mode == ModeUnsatisfiable {
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Content-Length", strconv.Itoa(len(rangeErrorBody)))
		h.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		h.Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, rangeErrorBody)
		}
		return nil
	}

	status := http.StatusOK
	if mode == ModeRange {
		status = http.StatusPartialContent
	}
	length := rng.Len()
	head := r.Method == http.MethodHead

	// Python returns for HEAD and for zero-length bodies before opening
	// the file; mirror that (and the open-before-headers rule for GET).
	var file *os.File
	if !head && length > 0 {
		f, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("rangefile: open %s: %w", path, err)
		}
		file = f
		defer file.Close()
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	if mode == ModeRange {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.Start, rng.End, size))
	}
	w.WriteHeader(status)

	if head || length == 0 {
		return nil
	}

	// Stream the slice in StreamChunkSize blocks, never loading the file
	// into RAM. Errors here (short read from a truncated file, broken
	// pipe from a gone client) are deliberately swallowed: headers are
	// already sent, mirroring Python's close_connection handling.
	section := io.NewSectionReader(file, rng.Start, length)
	bufp := chunkPool.Get().(*[]byte)
	defer chunkPool.Put(bufp)
	_, _ = io.CopyBuffer(w, section, *bufp)
	return nil
}

var chunkPool = sync.Pool{
	New: func() any {
		buf := make([]byte, StreamChunkSize)
		return &buf
	},
}

// parseRangeSyntax splits a trimmed header of the exact form
// "bytes=<first>-<last>" (case-insensitive unit, ASCII digits only) the
// way Python's re.fullmatch(r"bytes=([0-9]*)-([0-9]*)", ...) does.
// ok is false for anything that is not a full match, including
// multi-range headers (the comma fails the digit check, as it fails the
// Python regex; Python additionally nulls the match on ',' explicitly).
func parseRangeSyntax(header string) (first, last string, ok bool) {
	h := strings.TrimSpace(header)
	if h == "" {
		return "", "", false
	}
	const unit = "bytes="
	if len(h) < len(unit) || !strings.EqualFold(h[:len(unit)], unit) {
		return "", "", false
	}
	rest := h[len(unit):]
	dash := strings.IndexByte(rest, '-')
	if dash < 0 {
		return "", "", false
	}
	first, last = rest[:dash], rest[dash+1:]
	if !isASCIIDigits(first) || !isASCIIDigits(last) {
		return "", "", false
	}
	return first, last, true
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// digitStringCompare compares a non-negative decimal digit string to a
// non-negative number without converting the (possibly huge) string to an
// int, mirroring Python's _digit_string_compare: -1, 0 or 1 as
// digits <, == or > number. Callers guarantee digits is all ASCII digits
// and number >= 0.
func digitStringCompare(digits string, number int64) int {
	stripped := strings.TrimLeft(digits, "0")
	if stripped == "" {
		stripped = "0"
	}
	target := strconv.FormatInt(number, 10)
	switch {
	case len(stripped) < len(target):
		return -1
	case len(stripped) > len(target):
		return 1
	case stripped < target:
		return -1
	case stripped > target:
		return 1
	default:
		return 0
	}
}

// parseDigitString converts a digit string already proven (via
// digitStringCompare) to fit in an int64. Leading zeroes are stripped
// first, as in Python. The error return is unreachable by construction.
func parseDigitString(digits string) int64 {
	stripped := strings.TrimLeft(digits, "0")
	if stripped == "" {
		return 0
	}
	n, err := strconv.ParseInt(stripped, 10, 64)
	if err != nil {
		return 0
	}
	return n
}
