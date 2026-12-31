package recorder

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/ffconv"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// --- scripted fake API ---------------------------------------------------------

type enduranceAPI struct {
	mu sync.Mutex

	resolve  func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error)
	roomID   func(user string) (string, error)
	download func(call int, url string, emit func([]byte) bool) error

	resolveCalls  int
	roomIDCalls   int
	downloadCalls int
	refreshCalls  int
	tried         []string
}

func (f *enduranceAPI) GetRoomAndUserFromURL(context.Context, string) (string, string, error) {
	return "creator", "123", nil
}
func (f *enduranceAPI) GetUserFromRoomID(context.Context, string) (string, error) {
	return "creator", nil
}
func (f *enduranceAPI) GetRoomIDFromUser(_ context.Context, user string) (string, error) {
	f.mu.Lock()
	f.roomIDCalls++
	fn := f.roomID
	f.mu.Unlock()
	if fn != nil {
		return fn(user)
	}
	return "123", nil
}
func (f *enduranceAPI) ResolveStream(_ context.Context, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
	f.mu.Lock()
	f.resolveCalls++
	call := f.resolveCalls
	fn := f.resolve
	f.mu.Unlock()
	if fn != nil {
		return fn(call, roomID, user)
	}
	return true, nil, []tiktok.Stream{{URL: "https://cdn/fresh.flv", Format: "flv"}}, nil
}
func (f *enduranceAPI) DownloadLiveStream(_ context.Context, url string, emit func([]byte) bool) error {
	f.mu.Lock()
	f.downloadCalls++
	call := f.downloadCalls
	f.tried = append(f.tried, url)
	fn := f.download
	f.mu.Unlock()
	if fn != nil {
		return fn(call, url, emit)
	}
	emit(bytesRepeat('x', 8192))
	return nil
}
func (f *enduranceAPI) RefreshSessions() {
	f.mu.Lock()
	f.refreshCalls++
	f.mu.Unlock()
}
func (f *enduranceAPI) Shutdown() {}
func (f *enduranceAPI) Close()    {}

func (f *enduranceAPI) counts() (resolve, roomID, download, refresh int, tried []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resolveCalls, f.roomIDCalls, f.downloadCalls, f.refreshCalls, append([]string{}, f.tried...)
}

func bytesRepeat(b byte, n int) []byte {
	return []byte(strings.Repeat(string(b), n))
}

func enduranceJob(api *enduranceAPI, out string) *Job {
	return NewJob(&Job{
		Username:     "creator",
		StallTimeout: 600,
		FFmpegPath:   filepath.Join(os.TempDir(), "missing-ffmpeg-endurance-test.exe"),
		NewAPI:       func(string) API { return api },
	})
}

func collectEvents(job *Job) *eventCollector {
	c := &eventCollector{}
	job.OnEvent = c.add
	return c
}

type eventCollector struct {
	mu    sync.Mutex
	items []string
}

func (c *eventCollector) add(kind string, payload map[string]any) {
	if m, ok := payload["message"].(string); ok && m != "" {
		c.mu.Lock()
		c.items = append(c.items, m)
		c.mu.Unlock()
	}
}
func (c *eventCollector) joined() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.items, "\n")
}

func enduranceValidFLV() []byte {
	stream := flvHeader()
	for i := 0; i < 400; i++ {
		stream = append(stream, flvTag(int64(i*40), bytesRepeat('a', 32), 18)...)
	}
	return stream
}

// 1. Expired CDN URL (403) while live → session invalidation + refresh →
// resume into the same capture file with one continuous normalizer.
func TestEnduranceExpiredURLRefreshesAndResumes(t *testing.T) {
	flv := enduranceValidFLV()
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			return true, nil, []tiktok.Stream{{URL: "https://cdn/token2.flv", Format: "flv"}}, nil
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			if strings.HasSuffix(url, "token1.flv") {
				return &tiktok.HTTPStatusError{Code: 403, URL: url}
			}
			emit(flv)
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/token1.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	_, _, downloads, refresh, tried := api.counts()
	if downloads != 2 || tried[0] != "https://cdn/token1.flv" || tried[1] != "https://cdn/token2.flv" {
		t.Fatalf("downloads = %d, tried = %v, want token1 → refresh → token2", downloads, tried)
	}
	if refresh == 0 {
		t.Error("RefreshSessions not called on 403")
	}
	target := job.Stats().OutputFile
	if target == "" {
		target = out
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("output missing (%q): %v", target, err)
	}
	if int64(len(data)) != job.Stats().BytesWritten || len(data) < len(flv) {
		t.Errorf("output size = %d, bytes_written = %d, want >= %d", len(data), job.Stats().BytesWritten, len(flv))
	}
	if strings.Count(string(data), "FLV") != 1 {
		t.Error("resumed capture has duplicate FLV header")
	}
	if !strings.Contains(events.joined(), "Stream URL refreshed") {
		t.Errorf("missing refresh log: %s", events.joined())
	}
}

// 2. 401/403/429/503 responses are treated as transient, not as stream end,
// and Retry-After from a throttled room check is honored with jitter.
func TestEnduranceThrottled403RetriesWithRetryAfter(t *testing.T) {
	flv := enduranceValidFLV()
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			if call == 1 {
				return false, nil, nil, &tiktok.RateLimitedError{Msg: "waf", Status: 429, RetryAfter: "0.1"}
			}
			return true, nil, []tiktok.Stream{{URL: "https://cdn/token2.flv", Format: "flv"}}, nil
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			if strings.HasSuffix(url, "token1.flv") {
				return &tiktok.HTTPStatusError{Code: 403, URL: url}
			}
			emit(flv)
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	events := collectEvents(job)
	start := time.Now()
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/token1.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	resolves, _, downloads, _, tried := api.counts()
	if resolves != 2 || downloads != 3 {
		t.Fatalf("resolve = %d, downloads = %d, tried = %v; want 2 resolves and 3 download attempts", resolves, downloads, tried)
	}
	if tried[0] != "https://cdn/token1.flv" || tried[1] != "https://cdn/token1.flv" || tried[2] != "https://cdn/token2.flv" {
		t.Errorf("unexpected attempts: %v", tried)
	}
	if elapsed := time.Since(start); elapsed < 90*time.Millisecond {
		t.Errorf("elapsed = %v, want >= 90ms honoring Retry-After", elapsed)
	}
	if !strings.Contains(events.joined(), "backing off") {
		t.Errorf("missing backoff log: %s", events.joined())
	}
}

func TestEnduranceBackoffHonorsRetryAfterAndJitters(t *testing.T) {
	lo, hi := 4.5, 6.5
	for i := 0; i < 20; i++ {
		d := refreshBackoff(1, true, "5")
		if d < lo || d > hi {
			t.Fatalf("Retry-After 5s gave %.2fs, want [%.1f, %.1f]", d, lo, hi)
		}
	}
	seen := map[float64]bool{}
	for i := 0; i < 20; i++ {
		d := refreshBackoff(3, true, "")
		if d < 6.0 || d > 17.0 {
			t.Fatalf("throttle backoff(3) = %.2fs, want [6, 17]", d)
		}
		seen[d] = true
	}
	if len(seen) < 5 {
		t.Errorf("throttle backoff not jittered: %d distinct values", len(seen))
	}
	if d := refreshBackoff(1, true, "9999"); d > maxRetryAfterS*1.3 {
		t.Errorf("Retry-After not capped: %.1fs", d)
	}
}

// 3. Budget resets only after sustained healthy streaming; hourly cap stays.
func TestEnduranceBudgetSustainedSuccessReset(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newFailureBudget()
	b.windowStart = now
	for i := 0; i < 10; i++ {
		b.noteFailure(now)
	}
	if exceeded, _ := b.exceeded(now); exceeded {
		t.Fatal("10 failures should not exceed budget")
	}
	// Short healthy burst must NOT restore the consecutive budget.
	if b.noteBytes(now.Add(5*time.Second), 100_000, minStreamBytes) {
		t.Error("budget reset after only 5s of healthy bytes")
	}
	if b.consecutive != 10 {
		t.Errorf("consecutive = %d, want 10", b.consecutive)
	}
	// Sustained healthy streaming (time + bytes) restores consecutive budget.
	if !b.noteBytes(now.Add(25*time.Second), minStreamBytes, minStreamBytes) {
		t.Error("budget did not reset after sustained healthy streaming")
	}
	if b.consecutive != 0 || b.hourly != 10 {
		t.Errorf("consecutive = %d, hourly = %d, want 0 and 10", b.consecutive, b.hourly)
	}
	// Hourly cap still fires even after many successful intervals (each
	// sustained healthy burst resets the consecutive counter, not hourly).
	t0 := now.Add(30 * time.Second)
	for i := 0; i < maxFailedAttemptsPerHour; i++ {
		b.noteFailure(t0)
		// First byte starts the healthy clock; 25s later the budget resets.
		b.noteBytes(t0.Add(1*time.Second), minStreamBytes, minStreamBytes)
		b.noteBytes(t0.Add(26*time.Second), 0, minStreamBytes)
		t0 = t0.Add(10 * time.Millisecond)
	}
	if exceeded, reason := b.exceeded(now.Add(30 * time.Second)); !exceeded || !strings.Contains(reason, "hour") {
		t.Errorf("hourly cap not enforced: exceeded=%v reason=%q", exceeded, reason)
	}
	// Window rolls over after an hour.
	b.noteFailure(now.Add(2 * time.Hour))
	if b.hourly != 1 {
		t.Errorf("hourly = %d after window rollover, want 1", b.hourly)
	}
}

func TestEnduranceBudgetConsecutiveCap(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newFailureBudget()
	b.windowStart = now
	for i := 0; i < maxConsecutiveFailures-1; i++ {
		b.noteFailure(now)
	}
	if exceeded, _ := b.exceeded(now); exceeded {
		t.Fatal("below consecutive cap should not exceed")
	}
	b.noteFailure(now)
	if exceeded, reason := b.exceeded(now); !exceeded || !strings.Contains(reason, "consecutive") {
		t.Errorf("consecutive cap not enforced: %v %q", exceeded, reason)
	}
}

// 4. Truly ended stream: one known-ended verification stops attempts promptly.
func TestEnduranceLongRunTerminatesWhenTrulyOffline(t *testing.T) {
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			return false, nil, nil, nil
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			return &tiktok.HTTPStatusError{Code: 410, URL: url}
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.waitFn = func(float64, float64, float64) bool { return false }
	events := collectEvents(job)
	start := time.Now()
	if err := job.recordStream(api, "creator", "123",
		[]string{"https://cdn/a.flv", "https://cdn/b.flv", "https://cdn/c.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	_, _, downloads, _, _ := api.counts()
	if downloads > 3 {
		t.Errorf("download attempts = %d, want <= 3 (no hammering after confirmed end)", downloads)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("offline termination took %v, want prompt", elapsed)
	}
	if !strings.Contains(events.joined(), "Live stream ended") {
		t.Errorf("missing ended log: %s", events.joined())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("empty output not removed offline")
	}
}

// Unknown/throttled room status (API keeps failing) must also terminate via
// the reconnect budget instead of looping forever.
func TestEnduranceUnknownRoomStatusStopsAtBudget(t *testing.T) {
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			return false, nil, nil, &tiktok.RateLimitedError{Msg: "throttled", Status: 429, RetryAfter: "0"}
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			return &tiktok.HTTPStatusError{Code: 403, URL: url}
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.waitFn = func(float64, float64, float64) bool { return false }
	events := collectEvents(job)
	start := time.Now()
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	_, _, downloads, _, _ := api.counts()
	if downloads > maxConsecutiveFailures+2 {
		t.Errorf("download attempts = %d, want bounded by %d", downloads, maxConsecutiveFailures+2)
	}
	if elapsed := time.Since(start); elapsed > 60*time.Second {
		t.Errorf("unknown-status termination took %v", elapsed)
	}
	st := job.Stats()
	if st.Status != "stopped" || !strings.Contains(st.Message, "reconnect budget") {
		t.Errorf("status = %q message = %q, want stopped with reconnect budget reason", st.Status, st.Message)
	}
	if !strings.Contains(events.joined(), "Reconnect budget exhausted") {
		t.Errorf("missing budget log: %s", events.joined())
	}
}

// 5. Multiple rotations over a long session keep a single capture file and
// one continuous normalizer, without hitting the failure budget.
func TestEnduranceRepeatedRotationsStayContinuous(t *testing.T) {
	flv := enduranceValidFLV()
	rotations := 12
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			return true, nil, []tiktok.Stream{{URL: fmt.Sprintf("https://cdn/token%d.flv", call+1), Format: "flv"}}, nil
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			if call <= rotations {
				return &tiktok.HTTPStatusError{Code: 403, URL: url}
			}
			emit(flv)
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.StallTimeout = 600
	job.waitFn = func(float64, float64, float64) bool { return false }
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/token1.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	_, _, downloads, _, _ := api.counts()
	if downloads != rotations+1 {
		t.Fatalf("downloads = %d, want %d", downloads, rotations+1)
	}
	target := job.Stats().OutputFile
	if target == "" {
		target = out
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("output missing (%q): %v", target, err)
	}
	if strings.Count(string(data), "FLV") != 1 {
		t.Error("duplicate FLV header after repeated rotations")
	}
	if job.Stats().BytesWritten != int64(len(data)) {
		t.Errorf("bytes_written = %d, file = %d", job.Stats().BytesWritten, len(data))
	}
}

// 6. Room ID rotation while the creator is offline → follow the new room.
func TestEnduranceFollowsRotatedRoomID(t *testing.T) {
	flv := enduranceValidFLV()
	api := &enduranceAPI{
		roomID: func(user string) (string, error) { return "456", nil },
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			if roomID == "123" {
				return false, nil, nil, nil
			}
			return true, nil, []tiktok.Stream{{URL: "https://cdn/newroom.flv", Format: "flv"}}, nil
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			if strings.HasSuffix(url, "old.flv") {
				return &tiktok.HTTPStatusError{Code: 404, URL: url}
			}
			emit(flv)
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/old.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	if st := job.Stats(); st.RoomID != "456" {
		t.Errorf("room_id = %q, want 456", st.RoomID)
	}
	if !strings.Contains(events.joined(), "new live room") {
		t.Errorf("missing room-rotation log: %s", events.joined())
	}
}

// 7. Prompt stop during backoff.
func TestEnduranceStopHonoredDuringBackoff(t *testing.T) {
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			return false, nil, nil, &tiktok.RateLimitedError{Msg: "throttled", Status: 429, RetryAfter: "30"}
		},
		download: func(call int, url string, emit func([]byte) bool) error {
			return &tiktok.HTTPStatusError{Code: 429, URL: url}
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	done := make(chan error, 1)
	go func() { done <- job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out) }()
	time.Sleep(300 * time.Millisecond)
	job.RequestStop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("recordStream: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop not honored during backoff")
	}
	if !job.isStopped() {
		t.Error("job not stopped")
	}
}

// 8. HLS resiliency helpers and missing-binary fatal handling.
func TestEnduranceHLSFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		stderr string
		want   int
	}{
		{"ERROR:2026-01-01 00:00:00 Server returned 403 Forbidden", 403},
		{"HTTP error 404 Not Found", 404},
		{"Server returned 429 Too Many Requests", 429},
		{"Server returned 503 Service Unavailable", 503},
		{"connection timed out", 0},
	} {
		if got := hlsFailureStatus(tc.stderr); got != tc.want {
			t.Errorf("hlsFailureStatus(%q) = %d, want %d", tc.stderr, got, tc.want)
		}
	}
}

func TestEnduranceHLSMissingFFmpegFailsFast(t *testing.T) {
	api := &enduranceAPI{}
	job := enduranceJob(api, filepath.Join(t.TempDir(), "hls_flv.mp4"))
	_, _, downloads, _, _ := api.counts()
	_ = downloads
	start := time.Now()
	err := job.recordHLS(job.stopContext(), api, "creator", "123",
		[]string{"https://cdn/a.m3u8"}, filepath.Join(t.TempDir(), "hls_flv.mp4"))
	if err == nil || !strings.Contains(err.Error(), ffconv.MissingFFmpegMessage) {
		t.Fatalf("err = %v, want missing ffmpeg message", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("missing ffmpeg retried for %v", elapsed)
	}
	if job.Stats().StartedAt == 0 {
		t.Error("StartedAt not set, so chat could not be timed or saved")
	}
}

func TestEnduranceHLSAppendAttemptsStayRaw(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "hls_flv.mp4")
	part1 := enduranceValidFLV()
	part2 := enduranceValidFLV()
	p1 := filepath.Join(dir, "part1.flv")
	p2 := filepath.Join(dir, "part2.flv")
	if err := os.WriteFile(p1, part1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, part2, 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := appendHLSAttemptFLV(out, p1)
	if err != nil || first < minStreamBytes {
		t.Fatalf("first append = %d, err=%v", first, err)
	}
	second, err := appendHLSAttemptFLV(out, p2)
	if err != nil || second < minStreamBytes {
		t.Fatalf("second append = %d, err=%v", second, err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte{}, part1...), part2...)
	if !bytes.Equal(data, want) {
		t.Errorf("raw append altered capture bytes: got %d, want %d", len(data), len(want))
	}
	if strings.Count(string(data), "FLV") != 2 {
		t.Errorf("raw output has %d FLV headers, want 2 (stitcher handles dedup)", strings.Count(string(data), "FLV"))
	}

	// A non-FLV attempt must be discarded without touching the output.
	bad := filepath.Join(dir, "bad.flv")
	if err := os.WriteFile(bad, bytesRepeat('x', 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	before := len(data)
	n, err := appendHLSAttemptFLV(out, bad)
	if err != nil || n != 0 {
		t.Fatalf("bad append = %d, err=%v, want 0/nil", n, err)
	}
	after, _ := os.ReadFile(out)
	if len(after) != before {
		t.Errorf("bad attempt changed output size: %d -> %d", before, len(after))
	}
}

func TestEnduranceHLSConvertsValidCapture(t *testing.T) {
	ffmpeg := ffconv.ResolveFFmpeg("ffmpeg")
	if !ffconv.FFmpegAvailable(ffmpeg) {
		t.Skip("ffmpeg not available")
	}
	out := filepath.Join(t.TempDir(), "hls_flv.mp4")
	flvBytes, _ := realFLV(t)
	if err := os.WriteFile(out, flvBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	job := NewJob(&Job{Username: "creator", FFmpegPath: ffmpeg})
	if err := job.finishHLSCapture(out, false); err != nil {
		t.Fatalf("finishHLSCapture: %v", err)
	}
	st := job.Stats()
	if st.Status != "done" || !strings.HasSuffix(st.OutputFile, ".mp4") {
		t.Fatalf("status = %q output = %q, want done + mp4", st.Status, st.OutputFile)
	}
	if _, err := os.Stat(st.OutputFile); err != nil {
		t.Fatalf("converted mp4 missing: %v", err)
	}
}

func TestEnduranceInitialResolveThrottleRetries(t *testing.T) {
	calls := 0
	api := &enduranceAPI{
		resolve: func(call int, roomID, user string) (bool, map[string]any, []tiktok.Stream, error) {
			calls++
			if calls == 1 {
				return false, nil, nil, &tiktok.RateLimitedError{Msg: "throttled", Status: 429, RetryAfter: "0"}
			}
			return true, nil, []tiktok.Stream{{URL: "https://cdn/fresh.flv", Format: "flv"}}, nil
		},
	}
	job := enduranceJob(api, "")
	// runOnce builds its own output path; without OutputDir it lands in the
	// package directory.
	job.OutputDir = t.TempDir()
	if err := job.runOnce(); err != nil {
		t.Fatalf("runOnce: %v", err)
	}
	if calls != 2 {
		t.Errorf("initial resolve calls = %d, want 2 (one throttle retry)", calls)
	}
}

func TestEndurancePermanentResolveErrorDoesNotRetry(t *testing.T) {
	if isPermanentResolveError(&tiktok.RateLimitedError{Msg: "waf", Status: 403}) {
		t.Error("RateLimitedError must be retryable")
	}
	if isPermanentResolveError(fmt.Errorf("read: %w", errors.New("connection reset"))) {
		t.Error("transport error must be retryable")
	}
	if !isPermanentResolveError(errors.New("invalid room")) {
		t.Error("plain permanent error must not be retried")
	}
}
