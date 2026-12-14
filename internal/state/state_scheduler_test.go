package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/liveinfo"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

func TestSchedulerAutoRecordDoesNotWedge(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	s.SetAutoRecord("alice", true)
	s.ApplySettings(map[string]any{"auto_record": true})
	s.fetchOverride = func(username, liveURL, roomID string) liveinfo.Info {
		return liveinfo.Info{
			IsLive: true, Username: "alice", RoomID: "999", Viewers: 10,
			Streams: []tiktok.Stream{{Label: "SD", URL: "https://cdn.example/x.flv", Format: "flv"}},
		}
	}
	// Land a live check first (sets acc.Live), like the add-triggered bg check.
	if _, err := s.CheckAccount("alice", false); err != nil {
		t.Fatal(err)
	}
	if !s.Start() {
		t.Fatal("Start returned false")
	}
	defer s.Shutdown()

	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		// Wedge probe: can we take s.mu?
		locked := make(chan struct{})
		go func() {
			s.mu.Lock()
			s.mu.Unlock()
			close(locked)
		}()
		select {
		case <-locked:
		case <-time.After(3 * time.Second):
			buf := make([]byte, 1<<22)
			n := runtime.Stack(buf, true)
			dump := filepath.Join(os.TempDir(), "tlr-wedge-stacks.txt")
			_ = os.WriteFile(dump, buf[:n], 0o644)
			t.Fatalf("state mutex wedged; stacks at %s", dump)
		}
		s.mu.Lock()
		job, has := s.jobs["alice"]
		s.mu.Unlock()
		if has && job.Stats().Status != "" {
			return // auto-record fired (job may then fail on the fake room), no wedge
		}
		time.Sleep(500 * time.Millisecond)
	}
	buf := make([]byte, 1<<22)
	n := runtime.Stack(buf, true)
	dump := filepath.Join(os.TempDir(), "tlr-wedge-stacks.txt")
	_ = os.WriteFile(dump, buf[:n], 0o644)
	t.Fatalf("scheduler did not start recording within 30s; stacks at %s", dump)
}
