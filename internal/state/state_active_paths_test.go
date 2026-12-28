package state

import (
	"context"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/recorder"
)

// heldFakeAPI keeps a capture alive after RequestStop so tests can assert
// protection of an account-removed running job until the download is released.
type heldFakeAPI struct {
	stopAllFakeAPI
}

func (f *heldFakeAPI) DownloadLiveStream(_ context.Context, _ string, emit func([]byte) bool) error {
	if !emit(make([]byte, 5000)) {
		return nil
	}
	<-f.release
	return nil
}

func (f *heldFakeAPI) releaseNow() {
	f.releaseOnce.Do(func() { close(f.release) })
}

func startFakeRecording(t *testing.T, s *State, fake recorder.API) *recorder.Job {
	t.Helper()
	job := recorder.NewJob(&recorder.Job{
		Username:  "alice",
		RoomID:    "999",
		OutputDir: t.TempDir(),
		NewAPI:    func(string) recorder.API { return fake },
	})
	s.mu.Lock()
	s.jobs["alice"] = job
	s.runningJobs[job] = struct{}{}
	s.mu.Unlock()
	job.Start()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := job.Stats()
		if st.Status == "recording" && st.OutputFile != "" {
			return job
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("job never reached recording with output (status=%q file=%q)", job.Stats().Status, job.Stats().OutputFile)
	return nil
}

func waitJobDone(t *testing.T, job *recorder.Job) {
	t.Helper()
	select {
	case <-job.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("job did not exit in time")
	}
}

// ActiveRecordingPaths must not lock finished jobs in the UI or block
// delete/optimize/repair/trim and retention on completed recordings.
func TestActiveRecordingPathsOnlyRunningJobs(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	job := startFakeRecording(t, s, newStopAllFakeAPI())
	out := job.Stats().OutputFile
	key := resolveForCompare(out)
	if !s.ActiveRecordingPaths()[key] {
		t.Fatal("running job path not active")
	}
	if !s.IsActiveRecordingPath(out) {
		t.Fatal("running job path not reported by IsActiveRecordingPath")
	}

	job.RequestStop()
	waitJobDone(t, job)
	active := s.ActiveRecordingPaths()
	if active[key] || active[resolveForCompare(job.Stats().OutputFile)] {
		t.Fatal("finished job still marked active")
	}
	if s.IsActiveRecordingPath(out) || s.IsActiveRecordingPath(job.Stats().OutputFile) {
		t.Fatal("finished job path still reported active")
	}
}

// Removing an account stops its capture but must keep its output protected
// while the recorder goroutine is still draining/finalizing.
func TestRemoveAccountsWhileRunningKeepsPathActive(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	fake := &heldFakeAPI{}
	fake.release = make(chan struct{})
	job := startFakeRecording(t, s, fake)
	out := job.Stats().OutputFile
	key := resolveForCompare(out)

	removed := s.RemoveAccounts([]string{"alice"})
	if len(removed) != 1 || removed[0] != "alice" {
		t.Fatalf("removed = %v", removed)
	}
	if s.PublicAccount("alice") != nil {
		t.Fatal("removed account still public")
	}
	if !job.IsRunning() {
		t.Fatal("job exited before release")
	}
	if !s.ActiveRecordingPaths()[key] {
		t.Fatal("running job of removed account lost active-path protection")
	}

	fake.releaseNow()
	waitJobDone(t, job)
	if s.ActiveRecordingPaths()[key] {
		t.Fatal("finished job of removed account still protected")
	}
}

func TestShutdownStopsJobsAndIsIdempotent(t *testing.T) {
	s := newTestState(t, nil)
	select {
	case <-s.ShutdownCh():
		t.Fatal("shutdown channel closed before Shutdown")
	default:
	}
	s.Shutdown()
	select {
	case <-s.ShutdownCh():
	default:
		t.Fatal("shutdown channel not closed by Shutdown")
	}
	q := s.Subscribe()
	s.Broadcast("log", map[string]any{"log": "after shutdown"})
	select {
	case <-q:
		t.Error("Broadcast sent after Shutdown")
	default:
	}
	s.Shutdown() // repeated shutdown must be safe
}

func TestShutdownWaitsForActiveRecording(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("alice")
	job := startFakeRecording(t, s, newStopAllFakeAPI())
	out := job.Stats().OutputFile

	done := make(chan struct{})
	go func() {
		s.Shutdown()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Shutdown did not finish")
	}
	if job.IsRunning() {
		t.Fatal("Shutdown returned while job was still running")
	}
	if s.ActiveRecordingPaths()[resolveForCompare(out)] {
		t.Fatal("Shutdown left finished job path active")
	}
	s.Shutdown() // idempotent after a real shutdown
}

// StopAll must also request stop on running jobs detached from the account map.
func TestStopAllStopsDetachedRunningJobs(t *testing.T) {
	s := newTestState(t, nil)
	fake := &heldFakeAPI{}
	fake.release = make(chan struct{})
	job := startFakeRecording(t, s, fake)
	s.mu.Lock()
	delete(s.jobs, "alice")
	s.mu.Unlock()

	s.StopAll()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && job.Stats().Status != "stopping" {
		time.Sleep(20 * time.Millisecond)
	}
	if job.Stats().Status != "stopping" {
		t.Fatalf("detached job not asked to stop (status=%q)", job.Stats().Status)
	}
	fake.releaseNow()
	waitJobDone(t, job)
}
