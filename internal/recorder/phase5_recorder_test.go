package recorder

// Phase 5 ports from tests/test_recording_regressions.py,
// tests/test_recorder_health.py (remaining cases), tests/test_bugfixes.py
// (normalizer + recording status) and tests/test_audit_regressions.py
// (normalizer rollover/resync). Existing helpers flvHeader/flvTag/
// generateTestFLV/fakeAPI live in recorder_test.go.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// phase5TagTimestamps walks complete FLV tags (any payload size).
func phase5TagTimestamps(raw []byte) []int64 {
	var out []int64
	pos := 13
	for pos+11 <= len(raw) {
		size := int(raw[pos+1])<<16 | int(raw[pos+2])<<8 | int(raw[pos+3])
		total := 11 + size + 4
		if pos+total > len(raw) {
			break
		}
		out = append(out, int64(raw[pos+4])<<16|int64(raw[pos+5])<<8|int64(raw[pos+6])|int64(raw[pos+7])<<24)
		pos += total
	}
	return out
}

func phase5StampsEqual(t *testing.T, got, want []int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("timestamps = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("timestamps = %v, want %v", got, want)
		}
	}
}

func phase5Flv(ts int64) []byte { return flvTag(ts, []byte("abc"), 18) }

// --- normalizer ports --------------------------------------------------------

func TestPhase5NormalizerMalformedTagResync(t *testing.T) {
	// test_recording_regressions.MalformedTagTests
	stream := append(flvHeader(), phase5Flv(1000)...)
	bad := append([]byte{9, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0}, []byte("junk")...)
	stream = append(stream, bad...)
	stream = append(stream, phase5Flv(1040)...)
	stream = append(stream, phase5Flv(1080)...)

	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed(stream), nz.Finish()...)
	if nz.tagCount != 3 {
		t.Errorf("tag_count = %d, want 3", nz.tagCount)
	}
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{1000, 1040, 1080})
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header in output")
	}
}

func TestPhase5NormalizerOversizedTagBeforeFirstGood(t *testing.T) {
	// test_audit_regressions.RecordingAuditTests
	bad := append([]byte{18, 0xFF, 0xFF, 0xFF, 0, 0, 0, 0, 0, 0, 0}, []byte("junk")...)
	stream := append(flvHeader(), bad...)
	stream = append(stream, phase5Flv(1000)...)
	stream = append(stream, phase5Flv(1040)...)

	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed(stream), nz.Finish()...)
	if nz.tagCount != 2 {
		t.Errorf("tag_count = %d, want 2", nz.tagCount)
	}
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{1000, 1040})
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header in output")
	}
}

func TestPhase5NormalizerChunkSplitEquivalence(t *testing.T) {
	// test_recording_regressions.ChunkSplitEquivalenceTests
	stream := flvHeader()
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)
	stream = append(stream, flvHeader()...)
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)
	stream = append(stream, flvHeader()...)
	stream = append(stream, phase5Flv(0)...)

	var baseline []byte
	for _, width := range []int{1, 2, 3, 7, 13, 64, len(stream)} {
		nz := NewFlvTimestampNormalizer()
		var out []byte
		for i := 0; i < len(stream); i += width {
			end := i + width
			if end > len(stream) {
				end = len(stream)
			}
			out = append(out, nz.Feed(stream[i:end])...)
		}
		out = append(out, nz.Finish()...)
		if baseline == nil {
			baseline = out
		}
		if !bytes.Equal(out, baseline) {
			t.Errorf("width %d: output differs from width-1 baseline", width)
		}
		if nz.reconnects != 2 {
			t.Errorf("width %d: reconnects = %d, want 2", width, nz.reconnects)
		}
	}
	if strings.Count(string(baseline), "FLV") != 1 {
		t.Error("extra FLV header in baseline")
	}
	phase5StampsEqual(t, phase5TagTimestamps(baseline), []int64{0, 40, 80, 120, 160})
}

func TestPhase5NormalizerSplitReconnectAfterPartialTag(t *testing.T) {
	// test_recording_regressions.test_split_reconnect_header_after_partial_tag
	stream := flvHeader()
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)
	stream = append(stream, append([]byte{9, 0, 0, 200}, bytes.Repeat([]byte{0}, 11)...)...)
	stream = append(stream, flvHeader()...)
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)

	nz := NewFlvTimestampNormalizer()
	var out []byte
	for i := 0; i < len(stream); i++ {
		out = append(out, nz.Feed(stream[i:i+1])...)
	}
	out = append(out, nz.Finish()...)
	if nz.reconnects != 1 {
		t.Errorf("reconnects = %d, want 1", nz.reconnects)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header in output")
	}
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{0, 40, 80, 120})
}

func TestPhase5NormalizerCompleteTagsSurviveReconnectSameChunk(t *testing.T) {
	// test_bugfixes.NormalizerBugTests.test_complete_tags_survive_reconnect_in_same_chunk
	stream := flvHeader()
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, append([]byte{9, 0, 0, 200}, bytes.Repeat([]byte{0}, 11)...)...)
	stream = append(stream, flvHeader()...)
	stream = append(stream, phase5Flv(0)...)

	nz := NewFlvTimestampNormalizer()
	out := nz.Feed(stream)
	if nz.tagCount != 2 {
		t.Fatalf("after one feed tag_count = %d, want 2", nz.tagCount)
	}
	if nz.reconnects != 1 {
		t.Fatalf("reconnects = %d, want 1", nz.reconnects)
	}
	out = append(out, nz.Finish()...)
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{0, 40})
}

func TestPhase5NormalizerTwoReconnectsOneFeed(t *testing.T) {
	// test_recorder_health.test_two_reconnects_in_one_feed_are_both_spliced
	stream := flvHeader()
	for seg := 0; seg < 3; seg++ {
		if seg > 0 {
			stream = append(stream, flvHeader()...)
		}
		stream = append(stream, phase5Flv(0)...)
		stream = append(stream, phase5Flv(40)...)
	}
	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed(stream), nz.Finish()...)
	if nz.reconnects != 2 {
		t.Errorf("reconnects = %d, want 2", nz.reconnects)
	}
	if nz.splices != 2 {
		t.Errorf("splices = %d, want 2", nz.splices)
	}
	if strings.Count(string(out), "FLV") != 1 {
		t.Error("extra FLV header in output")
	}
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{0, 40, 80, 120, 160, 200})
}

func TestPhase5NormalizerStrictlyIncreasingAfterReconnect(t *testing.T) {
	// test_recorder_health.test_timestamps_stay_strictly_increasing_after_reconnect
	stream := flvHeader()
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)
	stream = append(stream, flvHeader()...)
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(0)...)
	stream = append(stream, phase5Flv(40)...)

	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed(stream), nz.Finish()...)
	stamps := phase5TagTimestamps(out)
	if len(stamps) != 5 {
		t.Fatalf("timestamps = %v, want 5 tags", stamps)
	}
	for i := 1; i < len(stamps); i++ {
		if !(stamps[i] > stamps[i-1]) {
			t.Fatalf("timestamps not strictly increasing: %v", stamps)
		}
	}
}

func TestPhase5NormalizerAvcConfigChanged(t *testing.T) {
	// test_recorder_health.test_changed_avc_config_is_detected
	avccA := []byte{0x01, 0x64, 0x00, 0x1f, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x1f, 0x01, 0x00, 0x04, 0x68, 0xea, 0xef}
	avccB := []byte{0x01, 0x64, 0x00, 0x1e, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x1e, 0x01, 0x00, 0x04, 0x68, 0xea, 0xef}
	seq := func(a []byte) []byte { return append([]byte{0x17, 0x00, 0, 0, 0}, a...) }

	nz := NewFlvTimestampNormalizer()
	stream := flvHeader()
	stream = append(stream, flvTag(0, seq(avccA), 9)...)
	stream = append(stream, flvTag(40, seq(avccA), 9)...)
	nz.Feed(stream)
	if nz.avcConfigChanged {
		t.Fatal("avc_config_changed after identical config")
	}
	stream2 := append(flvHeader(), flvTag(0, seq(avccB), 9)...)
	nz.Feed(stream2)
	if !nz.avcConfigChanged {
		t.Error("avc_config_changed = false after changed avcC, want true")
	}
	if !bytes.Equal(nz.firstAvcc, avccA) {
		t.Errorf("first_avcc = % x, want % x", nz.firstAvcc, avccA)
	}
}

func TestPhase5NormalizerExtendedTimestampRollover(t *testing.T) {
	// test_audit_regressions extended-timestamp rollover pair
	fwd := flvHeader()
	fwd = append(fwd, phase5Flv(0xFFFFF0)...)
	fwd = append(fwd, phase5Flv(0x1000010)...)
	nz := NewFlvTimestampNormalizer()
	out := append(nz.Feed(fwd), nz.Finish()...)
	if nz.splices != 0 {
		t.Errorf("forward rollover splices = %d, want 0", nz.splices)
	}
	phase5StampsEqual(t, phase5TagTimestamps(out), []int64{0xFFFFF0, 0x1000010})

	bwd := flvHeader()
	bwd = append(bwd, phase5Flv(0x1000010)...)
	bwd = append(bwd, phase5Flv(0x10)...)
	nz2 := NewFlvTimestampNormalizer()
	out2 := append(nz2.Feed(bwd), nz2.Finish()...)
	if nz2.splices != 1 {
		t.Fatalf("backward rollover splices = %d, want 1", nz2.splices)
	}
	stamps := phase5TagTimestamps(out2)
	if len(stamps) != 2 || !(stamps[1] > stamps[0]) {
		t.Errorf("backward rollover timestamps = %v, want strictly increasing", stamps)
	}
}

// --- TLS / network error classification -------------------------------------

func TestPhase5TLSErrorClassification(t *testing.T) {
	// test_recording_regressions.TlsErrorClassificationTests (Go-adapted errors)
	raw := errors.New("[SSL: DECRYPTION_FAILED_OR_BAD_RECORD_MAC] decryption failed or bad record mac (_ssl.c:2580)")
	if !isRetryableNetworkError(raw) || !isSSLError(raw) {
		t.Error("raw SSL text error must be retryable + ssl")
	}
	wrapped := fmt.Errorf("connection interrupted: %w", raw)
	if !isRetryableNetworkError(wrapped) || !isSSLError(wrapped) {
		t.Error("wrapped SSL error must be retryable + ssl")
	}
	if isRetryableNetworkError(errors.New("bad frame")) {
		t.Error("plain ValueError-analog must not be retryable")
	}
	if isSSLError(errors.New("decoder died")) {
		t.Error("plain RuntimeError-analog must not be ssl")
	}
	if !isRetryableNetworkError(fmt.Errorf("read: %w", io.ErrUnexpectedEOF)) {
		t.Error("IncompleteRead-analog (unexpected EOF) must be retryable")
	}
	if !isRetryableNetworkError(errors.New("[SSL: WRONG_VERSION_NUMBER] wrong version number")) {
		t.Error("OSError SSL-text analog must be retryable")
	}
	if !isRetryableNetworkError(fmt.Errorf("reset: %w", syscall.ECONNRESET)) {
		t.Error("connection-reset analog must be retryable")
	}
}

func TestPhase5SSLMentionInPlainErrorStaysFatal(t *testing.T) {
	// Python: _is_retryable_network_error(ValueError("ssl config missing"))
	// is False — a plain application error merely mentioning ssl is fatal.
	// Go text matching is restricted to strong TLS phrases for this reason.
	err := errors.New("ssl config missing")
	if isRetryableNetworkError(err) {
		t.Error("plain error mentioning ssl: retryable = true, want false (Python classification)")
	}
	if isSSLError(err) {
		t.Error("plain error mentioning ssl: isSSL = true, want false (Python classification)")
	}
}

// --- recordStream ports -------------------------------------------------------

type phase5DownloadFake struct {
	download      func(url string, emit func([]byte) bool) error
	resolveAlive  bool
	resolveStream []tiktok.Stream
	resolveErr    error
	resolveCalls  atomic.Int32
	refreshCalls  atomic.Int32
	tried         []string
}

func (f *phase5DownloadFake) GetRoomAndUserFromURL(context.Context, string) (string, string, error) {
	return "creator", "123", nil
}
func (f *phase5DownloadFake) GetUserFromRoomID(context.Context, string) (string, error) {
	return "creator", nil
}
func (f *phase5DownloadFake) GetRoomIDFromUser(context.Context, string) (string, error) {
	return "123", nil
}
func (f *phase5DownloadFake) ResolveStream(context.Context, string, string) (bool, map[string]any, []tiktok.Stream, error) {
	f.resolveCalls.Add(1)
	return f.resolveAlive, nil, f.resolveStream, f.resolveErr
}
func (f *phase5DownloadFake) DownloadLiveStream(_ context.Context, url string, emit func([]byte) bool) error {
	f.tried = append(f.tried, url)
	return f.download(url, emit)
}
func (f *phase5DownloadFake) RefreshSessions() { f.refreshCalls.Add(1) }
func (f *phase5DownloadFake) Shutdown()        {}
func (f *phase5DownloadFake) Close()           {}

func phase5MissingFFmpeg(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "missing-ffmpeg-test-binary.exe")
}

func phase5RealFLV(t *testing.T) ([]byte, string) {
	t.Helper()
	ffmpeg := ffconv.ResolveFFmpeg("ffmpeg")
	if !ffconv.FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	return generateTestFLV(t, ffmpeg), ffmpeg
}

func TestPhase5Record404BeforeAnyData(t *testing.T) {
	// test_recording_regressions.test_404_before_any_data_reports_ended_with_no_data
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{download: func(string, func([]byte) bool) error {
		return &tiktok.HTTPStatusError{Code: 404, URL: "https://cdn/a.flv"}
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	st := job.Stats()
	if st.Status != "error" {
		t.Errorf("status = %q, want error", st.Status)
	}
	if st.Message != "Stream ended with no data." {
		t.Errorf("message = %q, want %q", st.Message, "Stream ended with no data.")
	}
	if len(fake.tried) != 1 {
		t.Errorf("tried = %v, want exactly one attempt (no conversion)", fake.tried)
	}
	for _, p := range []string{out, filepath.Join(dir, "capture.flv"), filepath.Join(dir, "capture.mp4")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after no-data 404, want removed", p)
		}
	}
}

func TestPhase5Record404AfterCaptureConverts(t *testing.T) {
	// test_recording_regressions.test_404_after_capture_converts_instead_of_renaming
	// Go has no _convert stub seam; a real ffmpeg conversion of a real FLV
	// capture stands in for Python's patched _convert -> (final, True).
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	flvBytes, ffmpeg := phase5RealFLV(t)
	fake := &phase5DownloadFake{download: func(url string, emit func([]byte) bool) error {
		emit(flvBytes)
		return &tiktok.HTTPStatusError{Code: 404, URL: url}
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: ffmpeg})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	st := job.Stats()
	final := filepath.Join(dir, "capture.mp4")
	if st.Status != "done" {
		t.Fatalf("status = %q message = %q, want done", st.Status, st.Message)
	}
	if st.OutputFile != final {
		t.Errorf("output_file = %q, want %q", st.OutputFile, final)
	}
	if _, err := os.Stat(final); err != nil {
		t.Errorf("converted mp4 missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "capture.flv")); !os.IsNotExist(err) {
		t.Error("capture.flv exists; 404-after-capture must convert, not rename")
	}
}

func TestPhase5Record404FirstCDNRotates(t *testing.T) {
	// test_recording_regressions.test_404_on_first_cdn_rotates_when_nothing_captured_yet
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	flvBytes, ffmpeg := phase5RealFLV(t)
	fake := &phase5DownloadFake{download: func(url string, emit func([]byte) bool) error {
		if strings.HasSuffix(url, "a.flv") {
			return &tiktok.HTTPStatusError{Code: 404, URL: url}
		}
		emit(flvBytes)
		return nil
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: ffmpeg})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv", "https://cdn/b.flv"}, out)

	want := []string{"https://cdn/a.flv", "https://cdn/b.flv"}
	if strings.Join(fake.tried, ",") != strings.Join(want, ",") {
		t.Fatalf("tried = %v, want %v", fake.tried, want)
	}
	if st := job.Stats(); st.Status != "done" {
		t.Errorf("status = %q message = %q, want done", st.Status, st.Message)
	}
}

func TestPhase5Record5xxRotatesAndConverts(t *testing.T) {
	// test_recording_regressions.test_transient_5xx_rotates_and_still_converts_capture
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	flvBytes, ffmpeg := phase5RealFLV(t)
	fake := &phase5DownloadFake{download: func(url string, emit func([]byte) bool) error {
		if strings.HasSuffix(url, "a.flv") {
			return &tiktok.HTTPStatusError{Code: 503, URL: url}
		}
		emit(flvBytes)
		return nil
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: ffmpeg})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv", "https://cdn/b.flv"}, out)

	want := []string{"https://cdn/a.flv", "https://cdn/b.flv"}
	if strings.Join(fake.tried, ",") != strings.Join(want, ",") {
		t.Fatalf("tried = %v, want %v", fake.tried, want)
	}
	if st := job.Stats(); st.Status != "done" {
		t.Errorf("status = %q message = %q, want done", st.Status, st.Message)
	}
}

func TestPhase5RecordFatalErrorRenamesPartial(t *testing.T) {
	// test_recording_regressions.test_fatal_stream_error_renames_partial_capture
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	payload := bytes.Repeat([]byte("x"), 5000)
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		emit(payload)
		return errors.New("decoder died")
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	honest := filepath.Join(dir, "capture.flv")
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("misnamed capture_flv.mp4 still exists after fatal error")
	}
	got, err := os.ReadFile(honest)
	if err != nil {
		t.Fatalf("honest flv missing: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("honest flv payload = %d bytes, want the original 5000", len(got))
	}
	st := job.Stats()
	if st.OutputFile != honest {
		t.Errorf("output_file = %q, want %q", st.OutputFile, honest)
	}
	if st.Status != "error" {
		t.Errorf("status = %q, want error", st.Status)
	}
}

func TestPhase5RecordNonNetworkErrorStaysFatal(t *testing.T) {
	// test_recording_regressions.test_non_network_error_remains_fatal
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		emit(bytes.Repeat([]byte("x"), 5000))
		return errors.New("corrupt internal state")
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	st := job.Stats()
	if st.Status != "error" {
		t.Errorf("status = %q, want error", st.Status)
	}
	// The fatal message must survive the honest .flv rename (no trailing
	// no-data fallback overwrite).
	if !strings.Contains(st.Message, "corrupt internal state") {
		t.Errorf("fatal message = %q, want it to contain %q (Python test_non_network_error_remains_fatal)", st.Message, "corrupt internal state")
	}
	if len(fake.tried) != 1 {
		t.Errorf("tried = %v, want a single attempt (no retry)", fake.tried)
	}
}

func TestPhase5RecordLowDiskStopsWithClearReason(t *testing.T) {
	// test_recorder_health.HealthGuardTests (impossible threshold fires the
	// guard on the first chunk in Go, where the check is pre-write).
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		emit(bytes.Repeat([]byte("x"), 4096))
		return nil
	}}
	job := NewJob(&Job{Username: "creator", MinFreeGB: 1e9, StallTimeout: 5, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	st := job.Stats()
	if st.Status != "stopped" {
		t.Errorf("status = %q, want stopped", st.Status)
	}
	if st.Message != "Stopped: low disk space" {
		t.Errorf("message = %q, want %q", st.Message, "Stopped: low disk space")
	}
	if !job.isStopped() {
		t.Error("stop event not set after low-disk guard")
	}
}

func TestPhase5RecordUserStopNotReportedDone(t *testing.T) {
	// test_bugfixes.test_user_stop_is_not_reported_as_done (real convert)
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	flvBytes, ffmpeg := phase5RealFLV(t)
	job := NewJob(&Job{Username: "creator", MinFreeGB: 0, StallTimeout: 60, FFmpegPath: ffmpeg})
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		emit(flvBytes)
		job.RequestStop()
		emit([]byte{})
		return nil
	}}
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	st := job.Stats()
	if st.Status != "stopped" {
		t.Fatalf("status = %q message = %q, want stopped (not done)", st.Status, st.Message)
	}
	if !strings.Contains(st.Message, "Stopped") {
		t.Errorf("message = %q, want it to mention Stopped", st.Message)
	}
}

func TestPhase5RecordDurationLimitDoesNotRotate(t *testing.T) {
	// test_bugfixes.test_duration_limit_does_not_rotate_cdns
	// Python used duration=-1 (already exceeded); Go checks DurationSec>0
	// against the session clock, so sleep past the 1s limit between chunks.
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		if !emit([]byte("abc")) {
			return nil
		}
		time.Sleep(1200 * time.Millisecond)
		emit([]byte("abc"))
		return nil
	}}
	job := NewJob(&Job{Username: "creator", DurationSec: 1, StallTimeout: 60, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123",
		[]string{"https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"}, out)

	if len(fake.tried) != 1 {
		t.Errorf("tried = %v, want exactly 1 CDN (duration limit must not rotate)", fake.tried)
	}
	if st := job.Stats(); st.Status != "stopped" {
		t.Errorf("status = %q, want stopped", st.Status)
	}
}

func TestPhase5RecordStallRotatesCDN(t *testing.T) {
	// test_recording_regressions.test_stall_rotates_cdn_between_chunks
	// Wall-clock adaptation: 0.25s stall timeout, 0.8s gap between chunks.
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{resolveAlive: true, download: func(url string, emit func([]byte) bool) error {
		if strings.HasSuffix(url, "a.flv") {
			emit(bytes.Repeat([]byte("x"), 100))
			time.Sleep(800 * time.Millisecond)
			emit(bytes.Repeat([]byte("x"), 100))
			return nil
		}
		emit(bytes.Repeat([]byte("x"), 5000))
		return nil
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 0.25, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv", "https://cdn/b.flv"}, out)

	want := []string{"https://cdn/a.flv", "https://cdn/b.flv"}
	if strings.Join(fake.tried, ",") != strings.Join(want, ",") {
		t.Errorf("tried = %v, want %v (stall must rotate)", fake.tried, want)
	}
}

func TestPhase5RecordTLSRetryPreservesBytes(t *testing.T) {
	// test_recording_regressions.test_ssl_error_retries_reconnect_and_preserves_bytes
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	attempts := 0
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		attempts++
		emit(bytes.Repeat([]byte("x"), 5000))
		if attempts == 1 {
			return fmt.Errorf("stream read: %w", errors.New("tls: decryption failed or bad record mac (handshake failure)"))
		}
		return nil
	}}
	var logMsgs []string
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.OnEvent = func(kind string, payload map[string]any) {
		if kind == "log" {
			if m, _ := payload["message"].(string); m != "" {
				logMsgs = append(logMsgs, m)
			}
		}
	}
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)

	if attempts != 2 {
		t.Errorf("download attempts = %d, want 2 (one TLS retry)", attempts)
	}
	joined := strings.Join(logMsgs, "\n")
	if !strings.Contains(joined, "TLS connection interrupted") {
		t.Errorf("log missing TLS label: %q", joined)
	}
	if !strings.Contains(joined, "reconnecting") {
		t.Errorf("log missing reconnecting: %q", joined)
	}
	if strings.Contains(joined, "decryption failed or bad record mac") {
		t.Errorf("raw TLS detail leaked into log events: %q", joined)
	}
	if got := job.Stats().BytesWritten; got < 10_000 {
		t.Errorf("bytes_written = %d, want >= 10000 (bytes preserved across retry)", got)
	}
}

func TestPhase5RecordRepeatedTLSRotatesAfterCap(t *testing.T) {
	// test_recording_regressions.test_repeated_ssl_errors_rotate_cdn_after_cap
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	counts := map[string]int{}
	fake := &phase5DownloadFake{download: func(url string, emit func([]byte) bool) error {
		counts[url]++
		if strings.HasSuffix(url, "c.flv") {
			emit(bytes.Repeat([]byte("x"), 5000))
			return nil
		}
		emit(bytes.Repeat([]byte("x"), 100))
		return errors.New("tls: handshake failure")
	}}
	var logMsgs []string
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.OnEvent = func(kind string, payload map[string]any) {
		if kind == "log" {
			if m, _ := payload["message"].(string); m != "" {
				logMsgs = append(logMsgs, m)
			}
		}
	}
	job.recordStream(fake, "creator", "123",
		[]string{"https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"}, out)

	if counts["https://cdn/a.flv"] != 5 {
		t.Errorf("a.flv attempts = %d, want 5 (retry cap)", counts["https://cdn/a.flv"])
	}
	if counts["https://cdn/b.flv"] != 5 {
		t.Errorf("b.flv attempts = %d, want 5 (retry cap)", counts["https://cdn/b.flv"])
	}
	if len(fake.tried) == 0 || fake.tried[len(fake.tried)-1] != "https://cdn/c.flv" {
		t.Errorf("last tried = %v, want c.flv success", fake.tried)
	}
	if !strings.Contains(strings.Join(logMsgs, "\n"), "trying next stream") {
		t.Errorf("log missing 'trying next stream': %q", strings.Join(logMsgs, "\n"))
	}
}

// --- lifecycle / output path --------------------------------------------------

func TestPhase5BuildOutputPathRejectsTraversal(t *testing.T) {
	// test_recording_regressions.OutputPathTests.test_gui_output_path_rejects_traversal
	job := NewJob(&Job{Username: "creator", OutputDir: "ignored"})
	for _, bad := range []string{"../evil", "a/b", `a\b`, "..", ".", "", "x/../y", "a\x00b"} {
		if _, err := job.buildOutputPath(bad); err == nil {
			t.Errorf("buildOutputPath(%q) accepted, want error", bad)
		}
	}
	plain := NewJob(&Job{Username: "creator"})
	name, err := plain.buildOutputPath("bad user!")
	if err != nil {
		t.Fatalf("buildOutputPath(bad user!): %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(name) })
	if !strings.HasPrefix(name, "TK_baduser_") {
		t.Errorf("name = %q, want TK_baduser_ prefix (unsafe chars stripped)", name)
	}
	if filepath.Base(name) != name {
		t.Errorf("name = %q, want a bare filename when no output dir is set", name)
	}
}

func TestPhase5RequestStopWhenNotRunning(t *testing.T) {
	// test_recording_regressions.test_request_stop_sets_event_when_not_running
	job := NewJob(&Job{Username: "creator"})
	// Never-started job: RequestStop returns false (Python: thread is
	// None) while still setting the stop event.
	if job.RequestStop() {
		t.Error("RequestStop on never-started job = true, want false (Python request_stop with no thread)")
	}
	if !job.isStopped() {
		t.Error("stop event not set after RequestStop on non-running job")
	}
}

func TestPhase5ConcurrentStartSingleRun(t *testing.T) {
	// test_recording_regressions.test_concurrent_start_creates_single_thread
	// Go seam: NewAPI call count (sync.Once around the goroutine).
	var apiCalls atomic.Int32
	fake := &phase5DownloadFake{download: func(string, func([]byte) bool) error { return nil }}
	job := NewJob(&Job{
		Username: "creator", RoomID: "123", OutputDir: t.TempDir(),
		FFmpegPath: phase5MissingFFmpeg(t),
		NewAPI: func(string) API {
			apiCalls.Add(1)
			return fake
		},
	})
	done := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		go func() {
			job.Start()
			done <- struct{}{}
		}()
	}
	for i := 0; i < 4; i++ {
		<-done
	}
	select {
	case <-job.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("job did not finish")
	}
	if got := apiCalls.Load(); got != 1 {
		t.Errorf("NewAPI calls = %d, want 1 (single run goroutine)", got)
	}
	// A Start after completion is still a no-op.
	job.Start()
	if got := apiCalls.Load(); got != 1 {
		t.Errorf("NewAPI calls after post-finish Start = %d, want 1", got)
	}
}

// --- prefetch ports (test_recording_regressions.PrefetchStreamTests) ---------

func phase5RunJob(t *testing.T, job *Job) {
	t.Helper()
	job.Start()
	select {
	case <-job.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("job did not finish in 30s")
	}
}

func phase5PrefetchJob(t *testing.T, fake *phase5DownloadFake, streams []tiktok.Stream, at float64) *Job {
	t.Helper()
	return NewJob(&Job{
		Username: "creator", RoomID: "123",
		OutputDir: t.TempDir(), FFmpegPath: phase5MissingFFmpeg(t),
		PrefetchedStreams: streams, PrefetchedAt: at,
		NewAPI: func(string) API { return fake },
	})
}

func TestPhase5PrefetchFreshSkipsResolve(t *testing.T) {
	fake := &phase5DownloadFake{resolveAlive: true, download: func(_ string, emit func([]byte) bool) error {
		emit(bytes.Repeat([]byte("x"), 5000))
		return nil
	}}
	job := phase5PrefetchJob(t, fake,
		[]tiktok.Stream{{URL: "https://cdn/prefetched.flv", Label: "sd", Format: "flv"}},
		float64(time.Now().Unix()))
	phase5RunJob(t, job)
	if got := fake.resolveCalls.Load(); got != 0 {
		t.Errorf("resolve calls = %d, want 0 (fresh prefetch trusted)", got)
	}
	if len(fake.tried) != 1 || fake.tried[0] != "https://cdn/prefetched.flv" {
		t.Errorf("tried = %v, want the prefetched URL", fake.tried)
	}
}

func TestPhase5PrefetchStaleFallsBackToResolve(t *testing.T) {
	fake := &phase5DownloadFake{
		resolveAlive:  true,
		resolveStream: []tiktok.Stream{{URL: "https://cdn/fresh.flv", Format: "flv"}},
		download: func(_ string, emit func([]byte) bool) error {
			emit(bytes.Repeat([]byte("x"), 5000))
			return nil
		},
	}
	job := phase5PrefetchJob(t, fake,
		[]tiktok.Stream{{URL: "https://cdn/old.flv", Format: "flv"}},
		float64(time.Now().Unix())-60)
	phase5RunJob(t, job)
	if got := fake.resolveCalls.Load(); got != 1 {
		t.Errorf("resolve calls = %d, want 1 (stale prefetch ignored)", got)
	}
	if len(fake.tried) != 1 || fake.tried[0] != "https://cdn/fresh.flv" {
		t.Errorf("tried = %v, want the freshly resolved URL", fake.tried)
	}
}

func TestPhase5PrefetchExpiredURLsRefetchOnce(t *testing.T) {
	fake := &phase5DownloadFake{
		resolveAlive:  true,
		resolveStream: []tiktok.Stream{{URL: "https://cdn/fresh.flv", Format: "flv"}},
		download: func(url string, emit func([]byte) bool) error {
			if strings.HasSuffix(url, "expired.flv") {
				return nil // expired signed URL: connects, yields nothing
			}
			emit(bytes.Repeat([]byte("x"), 5000))
			return nil
		},
	}
	job := phase5PrefetchJob(t, fake,
		[]tiktok.Stream{{URL: "https://cdn/expired.flv", Format: "flv"}},
		float64(time.Now().Unix()))
	phase5RunJob(t, job)
	want := []string{"https://cdn/expired.flv", "https://cdn/fresh.flv"}
	if strings.Join(fake.tried, ",") != strings.Join(want, ",") {
		t.Errorf("tried = %v, want %v (prefetch first, one refetch)", fake.tried, want)
	}
	if got := fake.resolveCalls.Load(); got != 1 {
		t.Errorf("resolve calls = %d, want exactly 1 refetch", got)
	}
}

func TestPhase5PrefetchFreshTrustedEvenIfResolveOffline(t *testing.T) {
	fake := &phase5DownloadFake{resolveAlive: false, download: func(_ string, emit func([]byte) bool) error {
		emit(bytes.Repeat([]byte("x"), 5000))
		return nil
	}}
	job := phase5PrefetchJob(t, fake,
		[]tiktok.Stream{{URL: "https://cdn/just-ended.flv", Format: "flv"}},
		float64(time.Now().Unix()))
	phase5RunJob(t, job)
	if got := fake.resolveCalls.Load(); got != 0 {
		t.Errorf("resolve calls = %d, want 0 (fresh prefetch trusted within window)", got)
	}
	if len(fake.tried) != 1 || fake.tried[0] != "https://cdn/just-ended.flv" {
		t.Errorf("tried = %v, want the prefetched URL", fake.tried)
	}
}

// tests/test_stream_resilience.py: a TLS failure refreshes the API
// sessions before the retry (stale pooled TLS sessions are the usual cause).
func TestPhase5RecordTLSFailureRefreshesSessions(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	attempts := 0
	fake := &phase5DownloadFake{download: func(_ string, emit func([]byte) bool) error {
		attempts++
		emit(bytes.Repeat([]byte("x"), 5000))
		if attempts == 1 {
			return errors.New("tls: handshake failure")
		}
		return nil
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)
	if attempts != 2 {
		t.Fatalf("download attempts = %d, want 2 (TLS retry)", attempts)
	}
	if got := fake.refreshCalls.Load(); got != 1 {
		t.Errorf("RefreshSessions calls = %d, want 1 (refreshed before the TLS retry)", got)
	}
}

// Maintainer-reported live bug (2026-12-14): a recording ended after ~97s
// because the CDN closed the connection (clean EOF) while the creator was
// still live; the session converted instead of reconnecting. A candidate
// that streamed a usable segment for a while now verifies liveness on EOF
// and reconnects the same session; it only finishes when the room check
// confirms the live ended.
func TestPhase5RecordEOFReconnectsWhileLive(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	attempts := 0
	fake := &phase5DownloadFake{resolveAlive: true}
	fake.download = func(_ string, emit func([]byte) bool) error {
		attempts++
		emit(bytes.Repeat([]byte("x"), 5000))
		if attempts == 1 {
			// Simulate a long-lived segment the CDN then closes cleanly.
			time.Sleep(5100 * time.Millisecond)
			return nil
		}
		// Second segment: the live has now really ended.
		fake.resolveAlive = false
		return nil
	}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)
	if attempts != 2 {
		t.Fatalf("download attempts = %d, want 2 (EOF must reconnect while live, then finish on confirmed end)", attempts)
	}
}

// A late chunk after a lag on an already-healthy segment must be absorbed
// by the same candidate (the normaliser splices the jump), not end the
// session. The no-usable-segment case still rotates (see
// TestPhase5RecordStallRotatesCDN).
func TestPhase5RecordLagChunkContinuesSameCandidate(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	fake := &phase5DownloadFake{resolveAlive: true, download: func(url string, emit func([]byte) bool) error {
		if strings.HasSuffix(url, "a.flv") {
			emit(bytes.Repeat([]byte("x"), 5000))
			time.Sleep(800 * time.Millisecond)
			emit(bytes.Repeat([]byte("x"), 5000))
			return nil
		}
		emit(bytes.Repeat([]byte("x"), 5000))
		return nil
	}}
	job := NewJob(&Job{Username: "creator", StallTimeout: 0.25, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv", "https://cdn/b.flv"}, out)
	if len(fake.tried) != 1 || !strings.HasSuffix(fake.tried[0], "a.flv") {
		t.Errorf("tried = %v, want only a.flv (lag on a healthy segment must continue, not rotate/end)", fake.tried)
	}
}

// Maintainer-reported live bug (2026-12-14): a session kept showing
// RECORDING (and kept writing at full bitrate) long after the creator
// ended the live. The CDN never EOFs and never stalls in that state, so
// only the periodic liveness verification can finish it. Two consecutive
// known-ended checks must stop the emit loop even though chunks keep
// flowing; an unknown (error) check must never end a healthy stream.
func TestPhase5RecordPeriodicCheckEndsFlowingStream(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "capture_flv.mp4")
	emitted := 0
	fake := &phase5DownloadFake{resolveAlive: true}
	fake.download = func(_ string, emit func([]byte) bool) error {
		for i := 0; i < 2000; i++ {
			if i == 20 {
				fake.resolveAlive = false // creator ended; CDN keeps sending
			}
			if !emit(bytes.Repeat([]byte("x"), 5000)) {
				emitted = i + 1
				return nil
			}
			time.Sleep(5 * time.Millisecond)
		}
		emitted = 2000
		return nil
	}
	job := NewJob(&Job{Username: "creator", StallTimeout: 600, LiveCheckInterval: 0.05, FFmpegPath: phase5MissingFFmpeg(t)})
	job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)
	if emitted >= 2000 {
		t.Fatalf("download ran to its 2000-chunk cap; periodic check never ended the flowing stream")
	}
	if emitted > 200 {
		t.Errorf("emitted = %d chunks, want the session to finish shortly after the room ended", emitted)
	}
	if len(fake.tried) != 1 {
		t.Errorf("tried = %v, want a single download attempt", fake.tried)
	}
}

func TestPhase5RecordPeriodicCheckKeepsLiveAndUnknownStreams(t *testing.T) {
	for _, tc := range []struct {
		name        string
		resolveErr  error
		resolveLive bool
	}{
		{"still live", nil, true},
		{"status unknown", errors.New("room check failed"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out := filepath.Join(dir, "capture_flv.mp4")
			emitted := 0
			fake := &phase5DownloadFake{resolveAlive: tc.resolveLive, resolveErr: tc.resolveErr}
			fake.download = func(_ string, emit func([]byte) bool) error {
				for i := 0; i < 40; i++ {
					if !emit(bytes.Repeat([]byte("x"), 5000)) {
						return nil
					}
					emitted++
					time.Sleep(5 * time.Millisecond)
				}
				return nil
			}
			job := NewJob(&Job{Username: "creator", StallTimeout: 600, LiveCheckInterval: 0.05, FFmpegPath: phase5MissingFFmpeg(t)})
			job.recordStream(fake, "creator", "123", []string{"https://cdn/a.flv"}, out)
			if emitted != 40 {
				t.Errorf("emitted = %d chunks, want all 40 (periodic check must not end this stream)", emitted)
			}
			if fake.resolveCalls.Load() == 0 {
				t.Errorf("periodic liveness check never ran")
			}
		})
	}
}
