package state

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Regression for BUG-1 (Bug Hunter): POST /api/stop-all returned ok:true
// without stopping anything. The route now calls State.StopAll(); this
// locks in the semantics it relies on: every running job gets a stop
// request (and the manual-stop marker) instead of running to completion.

type stopAllFakeAPI struct {
	releaseOnce sync.Once
	release     chan struct{}
}

func newStopAllFakeAPI() *stopAllFakeAPI { return &stopAllFakeAPI{release: make(chan struct{})} }

func (f *stopAllFakeAPI) GetRoomAndUserFromURL(context.Context, string) (string, string, error) {
	return "alice", "999", nil
}
func (f *stopAllFakeAPI) GetUserFromRoomID(context.Context, string) (string, error) {
	return "alice", nil
}
func (f *stopAllFakeAPI) GetRoomIDFromUser(context.Context, string) (string, error) {
	return "999", nil
}
func (f *stopAllFakeAPI) ResolveStream(context.Context, string, string) (bool, map[string]any, []tiktok.Stream, error) {
	return true, nil, []tiktok.Stream{{Label: "SD", URL: "https://cdn.example/x.flv", Format: "flv"}}, nil
}
func (f *stopAllFakeAPI) DownloadLiveStream(ctx context.Context, _ string, emit func([]byte) bool) error {
	if !emit(make([]byte, 5000)) {
		return nil
	}
	select {
	case <-f.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *stopAllFakeAPI) RefreshSessions() {}
func (f *stopAllFakeAPI) Shutdown() {
	f.releaseOnce.Do(func() { close(f.release) })
}
func (f *stopAllFakeAPI) Close() {}

func TestStopAllStopsRunningJobs(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	fake := newStopAllFakeAPI()
	job := recorder.NewJob(&recorder.Job{
		Username:  "alice",
		RoomID:    "999",
		OutputDir: t.TempDir(),
		NewAPI: func(string) recorder.API {
			return fake
		},
	})
	s.mu.Lock()
	s.jobs["alice"] = job
	s.mu.Unlock()
	job.Start()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if job.Stats().Status == "recording" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.Stats().Status != "recording" {
		t.Fatalf("job never reached recording (status=%q)", job.Stats().Status)
	}

	s.StopAll()

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !job.IsRunning() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.IsRunning() {
		t.Fatal("job still running after StopAll")
	}
	s.mu.Lock()
	manual := s.manualStop["alice"]
	s.mu.Unlock()
	if !manual {
		t.Error("manualStop[alice] not set by StopAll's StopRecording")
	}
}
