package recorder

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

const wsaTimeoutText = "A connection attempt failed because the connected party did not properly respond after a period of time, or established connection failed because connected host has failed to respond."

// wsaRecvTimeout reproduces the Windows WSAETIMEDOUT (10060) chain from a
// live recording:
// "read tcp 192.168.1.240:59681->193.118.38.246:443: wsarecv: A connection
// attempt failed because the connected party did not properly respond..."
func wsaRecvTimeout() error {
	inner := fmt.Errorf("%s: %w", wsaTimeoutText, syscall.Errno(10060))
	return &url.Error{Op: "Get", URL: "https://cdn/a.flv", Err: &net.OpError{
		Op:     "read",
		Net:    "tcp",
		Source: &net.TCPAddr{IP: net.ParseIP("192.168.1.240"), Port: 59681},
		Addr:   &net.TCPAddr{IP: net.ParseIP("193.118.38.246"), Port: 443},
		Err:    &os.SyscallError{Syscall: "wsarecv", Err: inner},
	}}
}

func TestWSAETIMEDOUTClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"reported wsarecv chain", wsaRecvTimeout(), true},
		{"raw Windows text", errors.New("read tcp 192.168.1.240:59681->193.118.38.246:443: wsarecv: " + wsaTimeoutText), true},
		{"wsasend text", errors.New("write tcp ...: wsasend: " + wsaTimeoutText), true},
		{"wsa errno chain", fmt.Errorf("read failed: %w", syscall.Errno(10060)), true},
		{"wsa conn reset errno", fmt.Errorf("read failed: %w", syscall.Errno(10054)), true},
		{"standard timeout", fmt.Errorf("read: %w", syscall.ETIMEDOUT), true},
		{"plain bad frame", errors.New("bad frame"), false},
		{"ssl config missing", errors.New("ssl config missing"), false},
		{"decoder died", errors.New("decoder died"), false},
		{"invalid host config", errors.New("invalid host configuration"), false},
		{"canceled", context.Canceled, false},
		{"http 404", &tiktok.HTTPStatusError{Code: 404, URL: "https://cdn/a.flv"}, false},
	}
	for _, tc := range cases {
		if got := isRetryableNetworkError(tc.err); got != tc.want {
			t.Errorf("%s: isRetryableNetworkError = %v, want %v", tc.name, got, tc.want)
		}
	}
	if isSSLError(wsaRecvTimeout()) {
		t.Error("wsarecv timeout must not be classified as SSL/TLS")
	}
}

func TestWSAETIMEDOUTMidStreamReconnectsAndSaves(t *testing.T) {
	flv, ffmpeg := phase5RealFLV(t)
	api := &enduranceAPI{
		resolve: func(int, string, string) (bool, map[string]any, []tiktok.Stream, error) {
			return true, nil, []tiktok.Stream{{URL: "https://cdn/a.flv", Format: "flv"}}, nil
		},
		download: func(call int, _ string, emit func([]byte) bool) error {
			emit(flv)
			if call == 1 {
				return wsaRecvTimeout()
			}
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.FFmpegPath = ffmpeg
	job.waitFn = func(float64, float64, float64) bool { return false }
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}

	_, _, downloads, _, _ := api.counts()
	if downloads != 2 {
		t.Errorf("download attempts = %d, want 2 (one WSA timeout retry)", downloads)
	}
	logs := events.joined()
	if strings.Contains(logs, "Recording error") {
		t.Errorf("transient WSA timeout produced fatal Recording error: %s", logs)
	}
	if !strings.Contains(logs, "Network hiccup") || !strings.Contains(logs, "reconnecting") {
		t.Errorf("missing reconnect log: %s", logs)
	}
	st := job.Stats()
	if st.Status != "done" {
		t.Fatalf("status = %q message = %q, want done (saved recording)", st.Status, st.Message)
	}
	if st.BytesWritten < int64(len(flv)) {
		t.Errorf("bytes_written = %d, want >= %d", st.BytesWritten, len(flv))
	}
	if _, err := os.Stat(st.OutputFile); err != nil {
		t.Errorf("saved output missing: %v", err)
	}
}

func TestWSAETIMEDOUTOnConnectRetries(t *testing.T) {
	flv, ffmpeg := phase5RealFLV(t)
	api := &enduranceAPI{
		resolve: func(int, string, string) (bool, map[string]any, []tiktok.Stream, error) {
			return true, nil, []tiktok.Stream{{URL: "https://cdn/a.flv", Format: "flv"}}, nil
		},
		download: func(call int, _ string, emit func([]byte) bool) error {
			if call <= 2 {
				return wsaRecvTimeout()
			}
			emit(flv)
			return nil
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.FFmpegPath = ffmpeg
	job.waitFn = func(float64, float64, float64) bool { return false }
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}

	_, _, downloads, _, _ := api.counts()
	if downloads != 3 {
		t.Errorf("download attempts = %d, want 3 (two WSA timeout retries)", downloads)
	}
	if strings.Contains(events.joined(), "Recording error") {
		t.Errorf("transient connect WSA timeout produced fatal Recording error: %s", events.joined())
	}
	if st := job.Stats(); st.Status != "done" {
		t.Errorf("status = %q message = %q, want done", st.Status, st.Message)
	}
}

func TestWSAETIMEDOUTRepeatedStopsGracefully(t *testing.T) {
	api := &enduranceAPI{
		resolve: func(int, string, string) (bool, map[string]any, []tiktok.Stream, error) {
			return false, nil, nil, &tiktok.RateLimitedError{Msg: "throttled", Status: 429, RetryAfter: "0"}
		},
		download: func(int, string, func([]byte) bool) error {
			return wsaRecvTimeout()
		},
	}
	out := filepath.Join(t.TempDir(), "capture_flv.mp4")
	job := enduranceJob(api, out)
	job.StallTimeout = 0.01
	job.waitFn = func(float64, float64, float64) bool { return false }
	events := collectEvents(job)
	if err := job.recordStream(api, "creator", "123", []string{"https://cdn/a.flv"}, out); err != nil {
		t.Fatalf("recordStream: %v", err)
	}

	_, _, downloads, _, _ := api.counts()
	if downloads == 0 || downloads > maxNetworkRetries+1 {
		t.Errorf("download attempts = %d, want bounded retries (<= %d)", downloads, maxNetworkRetries+1)
	}
	if strings.Contains(events.joined(), "Recording error") {
		t.Errorf("repeated WSA timeouts produced fatal Recording error: %s", events.joined())
	}
	if st := job.Stats(); strings.Contains(st.Message, "Recording error") {
		t.Errorf("fatal message leaked into stats: %q", st.Message)
	}
}
