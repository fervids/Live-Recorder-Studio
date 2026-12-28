package state

import (
	"os"
	"strings"
	"testing"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
)

func TestRecordingErrorScrubsSignedURLAndSecrets(t *testing.T) {
	s := newTestState(t, nil)
	s.ApplySettings(map[string]any{
		"proxy":       "http://proxyuser:proxypass@127.0.0.1:8888",
		"webhook_url": "https://hooks.example.net/secret-webhook-token",
	})
	cookieJSON := `{"cookies":{"sessionid":"SUPER_SECRET_COOKIE"},"device_id":"DEVICE_SECRET_123"}`
	if err := os.WriteFile(s.cookiesPath, []byte(cookieJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	signed := "https://pull-flv-txt.tiktokcdn.com/stage/stream.flv?expiry=1767000000&signature=secret_signature_xyz"
	msg := "HTTP 403 for " + signed + " cookie=SUPER_SECRET_COOKIE device=DEVICE_SECRET_123 proxy=http://proxyuser:proxypass@127.0.0.1:8888"
	secrets := []string{
		"secret_signature_xyz", "pull-flv-txt.tiktokcdn.com", "expiry=1767000000",
		"SUPER_SECRET_COOKIE", "DEVICE_SECRET_123", "proxypass", "secret-webhook-token",
	}
	assertClean := func(label, text string) {
		t.Helper()
		for _, sec := range secrets {
			if strings.Contains(text, sec) {
				t.Errorf("%s leaked %q: %s", label, sec, text)
			}
		}
	}

	s.Log("error", msg)
	logs := s.Logs()
	assertClean("State.Log", logs[len(logs)-1].Message)

	job := recorder.NewJob(&recorder.Job{Username: "alice"})
	s.onJobEvent("alice", "error", map[string]any{"message": msg}, job)
	logs = s.Logs()
	assertClean("onJobEvent(error)", logs[len(logs)-1].Message)

	assertClean("notificationContent", s.notificationContent("Recording failed", "@alice: "+msg))
}
