package updater

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestAutoCheckPeriodicAndToggle(t *testing.T) {
	srv := releaseServer(t, "v9.9.9", 200)
	defer srv.Close()

	m := NewManager("8.2.8")
	m.apiURL = srv.URL
	m.autoCheckInterval = 25 * time.Millisecond
	var mu sync.Mutex
	checks := 0
	m.OnBroadcast = func(kind string, payload map[string]any) {
		if kind == "update_status" {
			mu.Lock()
			checks++
			mu.Unlock()
		}
	}
	m.StartAutoCheck()
	defer m.StopAutoCheck()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := checks
		mu.Unlock()
		if n >= 6 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	n := checks
	mu.Unlock()
	if n < 6 {
		t.Fatalf("periodic checks = %d, want >= 6", n)
	}

	m.SetAutoCheckEnabled(false)
	if m.AutoCheckEnabled() || m.Status()["auto_check"] != false {
		t.Fatal("auto check should be off")
	}
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	after := checks
	mu.Unlock()
	time.Sleep(90 * time.Millisecond)
	mu.Lock()
	final := checks
	mu.Unlock()
	if final != after {
		t.Fatalf("checks continued after disabling: %d -> %d", after, final)
	}
}

func TestAutoStageWithoutRelaunchAndInstallFastPath(t *testing.T) {
	m := NewManager("8.2.8")
	m.SignedEnabled = func() bool { return true }
	m.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) {
		return &SignedUpdate{Version: "8.3.0", Notes: "## Highlights\n- Nice things", Date: time.Now()}, nil
	}
	var installs int
	var relaunches int
	m.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		installs++
		progress(10, 10)
		return nil
	}
	m.OnInstalled = func() { relaunches++ }
	saved := map[string]string{}
	m.OnSaveUpdateField = func(key, value string) { saved[key] = value }
	var readyBroadcast bool
	m.OnBroadcast = func(kind string, payload map[string]any) {
		if kind == "update_ready" {
			readyBroadcast = true
		}
	}

	m.Check("8.2.8", true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !readyBroadcast {
		time.Sleep(10 * time.Millisecond)
	}
	if !readyBroadcast {
		t.Fatal("background staging did not broadcast update_ready")
	}
	if installs != 1 || relaunches != 0 {
		t.Fatalf("installs=%d relaunches=%d, want 1 and 0", installs, relaunches)
	}
	st := m.Status()
	if st["ready"] != true || st["state"] != "ready" || st["staged_version"] != "8.3.0" {
		t.Fatalf("staged status = %v", st)
	}
	if saved["update_notes_version"] != "8.3.0" || saved["update_notes"] == "" || saved["update_staged_version"] != "8.3.0" {
		t.Fatalf("saved update meta = %v", saved)
	}
	if err := m.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	if installs != 1 {
		t.Fatalf("Install re-downloaded already staged update: installs=%d", installs)
	}
	if notes := m.NotesFor("8.3.0"); notes == "" {
		t.Error("live notes not returned for installed version")
	}
}

func TestAutoStageWaitsForActiveRecordings(t *testing.T) {
	m := NewManager("8.2.8")
	recordings := []string{"alice"}
	m.OnActiveRecordings = func() []string { return recordings }
	m.SignedEnabled = func() bool { return true }
	m.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) {
		return &SignedUpdate{Version: "8.3.0", Notes: "notes"}, nil
	}
	var installs int
	m.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		installs++
		return nil
	}
	st := m.Check("8.2.8", true)
	if st["state"] != "available" || st["ready"] == true || st["can_stage"] != false {
		t.Fatalf("status while recording = %v", st)
	}
	time.Sleep(30 * time.Millisecond)
	if installs != 0 {
		t.Fatalf("staged while recording: installs=%d", installs)
	}
	if names := st["recording_names"].([]string); len(names) != 1 || names[0] != "alice" {
		t.Fatalf("recording_names = %v", st["recording_names"])
	}

	recordings = nil
	if err := m.Stage(context.Background()); err != nil {
		t.Fatal(err)
	}
	if installs != 1 || m.Status()["ready"] != true {
		t.Fatalf("stage after recordings ended: installs=%d status=%v", installs, m.Status())
	}
}

func TestNotesForFallbackAndRestoreMeta(t *testing.T) {
	m := NewManager("8.2.8")
	m.ReleaseNotes = func(version string) string {
		if version == "8.2.8" {
			return "## bundled notes"
		}
		return ""
	}
	if got := m.NotesFor("v8.2.8"); got != "## bundled notes" {
		t.Fatalf("bundled notes = %q", got)
	}
	m.saveNotes("8.3.0", "## live notes")
	if got := m.NotesFor("8.3.0"); got != "## live notes" {
		t.Fatalf("live notes = %q", got)
	}
	m.RestoreMeta("", "## live notes", "8.3.0")
	if got := m.NotesFor("8.3.0"); got != "## live notes" {
		t.Fatalf("restored notes = %q", got)
	}
	restored := NewManager("8.2.8")
	restored.RestoreMeta("v8.3.0", "", "")
	if restored.Status()["staged_version"] != "8.3.0" {
		t.Fatalf("restored staged version = %v", restored.Status()["staged_version"])
	}

	// Failed staging keeps the update available for a manual retry.
	m.SignedEnabled = func() bool { return true }
	m.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) {
		return &SignedUpdate{Version: "8.3.0", Notes: "## live notes"}, nil
	}
	m.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		return errors.New("network down")
	}
	st := m.Check("8.2.8", true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && st["state"] == "available" {
		time.Sleep(10 * time.Millisecond)
		st = m.Status()
	}
	if st["available"] != true || st["ready"] == true {
		t.Fatalf("failed background stage clobbered status: %v", st)
	}
}
