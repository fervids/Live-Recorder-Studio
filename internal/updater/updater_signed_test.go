package updater

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSignedCheckPaths(t *testing.T) {
	enabled := func() bool { return true }

	// Available signed update.
	m := NewManager("7.9.11")
	m.SignedEnabled = enabled
	m.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) {
		return &SignedUpdate{Version: "8.0.0", Notes: "big", Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}, nil
	}
	st := m.Check("7.9.11", true)
	if st["state"] != "available" || st["available"] != true || st["latest"] != "8.0.0" || st["tag"] != "v8.0.0" || st["published_at"] != "2026-12-01T00:00:00Z" {
		t.Errorf("signed available status = %v", st)
	}
	// Status shape includes SemVer upgrade metadata and the new checker fields.
	for _, key := range []string{"state", "version", "available", "latest", "tag", "notes", "url", "published_at", "error", "upgrade_type", "channel", "ready", "staged_version", "notes_version", "auto_check", "check_interval", "can_stage", "recording_names", "signed"} {
		if _, ok := st[key]; !ok {
			t.Errorf("status missing %q: %v", key, st)
		}
	}
	if st["notes_version"] != "8.0.0" || st["ready"] != false {
		t.Errorf("notes/ready status = %v", st)
	}

	// Up to date.
	m2 := NewManager("7.9.11")
	m2.SignedEnabled = enabled
	m2.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) { return nil, nil }
	st = m2.Check("7.9.11", true)
	if st["state"] != "up_to_date" || st["available"] != false || st["latest"] != "7.9.11" {
		t.Errorf("signed up_to_date status = %v", st)
	}

	// Signed error surfaces the generic message (no fallback offer).
	m3 := NewManager("7.9.11")
	m3.SignedEnabled = enabled
	m3.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) { return nil, errors.New("boom") }
	st = m3.Check("7.9.11", true)
	if st["state"] != "error" || st["available"] != false {
		t.Errorf("signed error status = %v", st)
	}

	// Disabled signed updater falls through to GitHub (handled in other tests).
	m4 := NewManager("7.9.11")
	srv := releaseServer(t, "v9.9.9", 200)
	defer srv.Close()
	m4.apiURL = srv.URL
	m4.SignedEnabled = func() bool { return false }
	m4.SignedCheck = func(ctx context.Context) (*SignedUpdate, error) {
		t.Error("signed check must not run when disabled")
		return nil, nil
	}
	st = m4.Check("7.9.11", true)
	if st["state"] != "available" || st["latest"] != "9.9.9" {
		t.Errorf("fallback status = %v", st)
	}
}

func TestSignedInstall(t *testing.T) {
	// Unavailable in plain builds.
	m := NewManager("7.9.11")
	if err := m.Install(context.Background()); !errors.Is(err, ErrInstallUnavailable) {
		t.Errorf("plain Install err = %v, want ErrInstallUnavailable", err)
	}

	// Successful install broadcasts progress and fires OnInstalled via Notify.
	m2 := NewManager("7.9.11")
	m2.SignedEnabled = func() bool { return true }
	var kinds []string
	m2.OnBroadcast = func(kind string, payload map[string]any) { kinds = append(kinds, kind) }
	m2.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		progress(50, 100)
		return nil
	}
	if err := m2.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, k := range kinds {
		if k == "update_progress" {
			found = true
		}
	}
	if !found {
		t.Errorf("broadcasts = %v, want update_progress", kinds)
	}
	installed := false
	m2.OnInstalled = func() { installed = true }
	m2.NotifyInstalled()
	if !installed {
		t.Error("OnInstalled not called")
	}

	// Failed install resets to error state.
	m3 := NewManager("7.9.11")
	m3.SignedEnabled = func() bool { return true }
	m3.SignedInstall = func(ctx context.Context, progress func(downloaded, total int64)) error {
		return errors.New("signature mismatch")
	}
	if err := m3.Install(context.Background()); err == nil {
		t.Fatal("want install error")
	}
	if st := m3.Status(); st["state"] != "error" || st["available"] != false {
		t.Errorf("post-failure status = %v", st)
	}
}
