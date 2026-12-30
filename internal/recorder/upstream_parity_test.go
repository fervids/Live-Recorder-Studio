package recorder

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuickCloseDelay(t *testing.T) {
	for _, tc := range []struct {
		closes int
		want   float64
	}{
		{0, 0}, {1, 0}, {2, 4}, {3, 8}, {4, 10}, {9, 10},
	} {
		if got := quickCloseDelay(tc.closes); got != tc.want {
			t.Errorf("quickCloseDelay(%d) = %v, want %v", tc.closes, got, tc.want)
		}
	}
}

func TestHLSInputArgsHeadersAndTimeout(t *testing.T) {
	args := hlsInputArgs("https://cdn.example/live.m3u8?token=1")
	join := strings.Join(args, "\n")
	if !strings.Contains(join, "-rw_timeout\n15000000") {
		t.Errorf("missing 15s HTTP read timeout in %q", join)
	}
	ua := ""
	headers := ""
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-user_agent":
			ua = args[i+1]
		case "-headers":
			headers = args[i+1]
		}
	}
	if !strings.Contains(ua, "Chrome/") {
		t.Errorf("user_agent = %q, want Chrome identity UA", ua)
	}
	if !strings.Contains(headers, "Referer: https://www.tiktok.com/\r\n") {
		t.Errorf("headers missing TikTok Referer: %q", headers)
	}
	if !strings.Contains(headers, "Origin: https://www.tiktok.com\r\n") {
		t.Errorf("headers missing TikTok Origin: %q", headers)
	}
	if strings.Contains(strings.ToLower(join), "cookie") {
		t.Errorf("HLS input args must never carry session cookies: %q", join)
	}
}

func TestHLSFFmpegArgsSessionDuration(t *testing.T) {
	args := hlsFFmpegArgs("https://cdn.example/live.m3u8", "part.flv", 12.5)
	if !strings.Contains(strings.Join(args, " "), "-t 12.500") {
		t.Errorf("missing capped -t in %v", args)
	}
	unlimited := hlsFFmpegArgs("https://cdn.example/live.m3u8", "part.flv", 0)
	for _, a := range unlimited {
		if a == "-t" {
			t.Errorf("unexpected -t in unlimited args: %v", unlimited)
		}
	}
}

func TestGroupByProtocolPerCandidate(t *testing.T) {
	groups := groupByProtocol([]string{
		"https://cdn/a.m3u8", "https://cdn/b.m3u8",
		"https://cdn/c.flv", "https://cdn/d.m3u8",
		"rtmp://cdn/skip",
	})
	if len(groups) != 3 || groups[0].hls != true || len(groups[0].urls) != 2 ||
		groups[1].hls != false || groups[1].urls[0] != "https://cdn/c.flv" ||
		groups[2].hls != true || groups[2].urls[0] != "https://cdn/d.m3u8" {
		t.Fatalf("groups = %+v", groups)
	}
}

func TestRecordURLsDispatchesHLSBeforeFLV(t *testing.T) {
	flv := enduranceValidFLV()
	api := &enduranceAPI{}
	api.download = func(_ int, _ string, emit func([]byte) bool) error {
		// Only reached by the FLV candidate (HLS uses ffmpeg, which fails fast).
		emit(flv)
		return nil
	}
	out := filepath.Join(t.TempDir(), "mixed_flv.mp4")
	job := enduranceJob(api, out)
	job.FFmpegPath = phase5MissingFFmpeg(t) // HLS group fails fast; FLV group must still run
	defer job.closeStop()

	err := job.recordURLs(job.stopContext(), api, "creator", "123",
		[]string{"https://cdn/a.m3u8", "https://cdn/b.flv"}, out)
	if err != nil {
		t.Fatalf("recordURLs: %v", err)
	}
	_, _, downloads, _, tried := api.counts()
	if downloads != 1 || len(tried) != 1 || tried[0] != "https://cdn/b.flv" {
		t.Fatalf("downloads = %d, tried = %v, want only the FLV candidate", downloads, tried)
	}
}

func TestQuickCloseBackoffAndRawCapture(t *testing.T) {
	flv := enduranceValidFLV()
	var waits []float64
	attempts := 0
	out := filepath.Join(t.TempDir(), "quick_flv.mp4")
	api := &enduranceAPI{}
	job := enduranceJob(api, out)
	api.download = func(_ int, _ string, emit func([]byte) bool) error {
		attempts++
		emit(flv)
		if attempts == 1 {
			// A healthy initial segment, then the server starts closing fast.
			time.Sleep(5100 * time.Millisecond)
			emit(flv)
		} else if attempts == 5 {
			job.RequestStop()
		}
		return nil
	}
	job.waitFn = func(seconds, _, _ float64) bool {
		waits = append(waits, seconds)
		return false
	}
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	if len(waits) != 2 || waits[0] != 4 || waits[1] != 8 {
		t.Errorf("backoff waits = %v, want [4 8]", waits)
	}
	logs := events.joined()
	if !strings.Contains(logs, "The server closed the stream after 0s while the user is still live") {
		t.Errorf("missing quick-close log: %s", logs)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		// Conversion with missing ffmpeg preserves raw capture under .flv.
		data, err = os.ReadFile(filepath.Join(filepath.Dir(out), "quick.flv"))
		if err != nil {
			t.Fatalf("raw output missing: %v", err)
		}
	}
	want := bytes.Repeat(flv, 6) // two chunks on first connection + one on each of five
	if !bytes.Equal(data, want) {
		t.Errorf("raw capture = %d bytes, want %d verbatim bytes", len(data), len(want))
	}
	if strings.Count(string(data), "FLV") != 6 {
		t.Errorf("quick-close reconnect headers stripped: %d FLV headers", strings.Count(string(data), "FLV"))
	}
}

func TestRecoveryStallLog(t *testing.T) {
	flv := enduranceValidFLV()
	out := filepath.Join(t.TempDir(), "stall_flv.mp4")
	api := &enduranceAPI{}
	job := enduranceJob(api, out)
	api.download = func(call int, _ string, emit func([]byte) bool) error {
		emit(flv)
		if call == 1 {
			time.Sleep(5100 * time.Millisecond)
			emit(flv)
		}
		job.RequestStop()
		return nil
	}
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}
	if !strings.Contains(events.joined(), "No data for 5s, then the stream resumed.") {
		t.Errorf("missing recovery stall log: %s", events.joined())
	}
}

func TestWaitCappedByRemainingDuration(t *testing.T) {
	job := NewJob(&Job{Username: "creator", DurationSec: 3})
	defer job.closeStop()
	session := &captureSession{job: job, started: time.Now().Add(-1 * time.Second)}
	var waits []float64
	job.waitFn = func(seconds, _, _ float64) bool {
		waits = append(waits, seconds)
		return false
	}
	if session.waitCapped(30, 0.25, 0.75) {
		t.Fatal("waitCapped stopped before duration elapsed")
	}
	if len(waits) != 1 || waits[0] > 2.0 || waits[0] <= 0 {
		t.Errorf("capped wait = %v, want (0, 2]", waits)
	}
	session.started = time.Now().Add(-4 * time.Second)
	if !session.waitCapped(1, 0, 0) {
		t.Error("waitCapped did not stop after duration elapsed")
	}
	if len(waits) != 1 {
		t.Errorf("unexpected extra wait after duration elapsed: %v", waits)
	}
	if st := job.Stats(); st.Message != "Stopped: duration limit reached" {
		t.Errorf("message = %q, want duration limit reached", st.Message)
	}
}
