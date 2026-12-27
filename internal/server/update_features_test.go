package server

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/fervids/Live-Recorder-Studio/internal/state"
	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/updater"
)

func newUpdateTestServer(t *testing.T) (*httptest.Server, *Server, *updater.Manager, *[]string, *bool) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	dir := t.TempDir()
	appState := state.New(st, dir, filepath.Join(dir, "cookies.json"))
	srv := New(appState, fstest.MapFS{"index.html": {Data: []byte("ok")}}, false, dir)
	upd := updater.NewManager(state.Version)
	upd.SignedEnabled = func() bool { return true }
	upd.SignedCheck = func(context.Context) (*updater.SignedUpdate, error) {
		return &updater.SignedUpdate{Version: "9.0.0", Notes: "## Live notes\n- Nice"}, nil
	}
	upd.SignedInstall = func(context.Context, func(int64, int64)) error { return nil }
	srv.Updater = upd
	srv.ReleaseNotes = func(version string) string {
		if version == state.Version {
			return "## Bundled notes"
		}
		return ""
	}
	active := []string{}
	srv.ActiveRecordings = func() []string { return active }
	settingsHookCalled := false
	srv.OnSettingsSaved = func(settings map[string]any) {
		upd.SetAutoCheckEnabled(settings["update_check_enabled"] != false)
		settingsHookCalled = true
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, srv, upd, &active, &settingsHookCalled
}

func TestUpdateNotesEndpoint(t *testing.T) {
	ts, srv, _, _, _ := newUpdateTestServer(t)

	code, data, _ := call(t, ts, "GET", "/api/update/notes?version="+state.Version, "")
	if code != 200 || data["notes"] != "## Bundled notes" || data["version"] != state.Version {
		t.Fatalf("bundled notes = %d %v", code, data)
	}
	st := srv.Updater.Check(state.Version, true)
	if st["available"] != true || st["notes"] != "## Live notes\n- Nice" {
		t.Fatalf("check status = %v", st)
	}
	code, data, _ = call(t, ts, "GET", "/api/update/notes", "")
	if code != 200 || data["version"] != "9.0.0" || data["notes"] != "## Live notes\n- Nice" {
		t.Fatalf("available notes = %d %v", code, data)
	}
}

func TestUpdateInstallRecordingGuardAndForce(t *testing.T) {
	ts, _, _, active, _ := newUpdateTestServer(t)
	*active = []string{"alice", "bob"}

	code, data, _ := call(t, ts, "POST", "/api/update/install", "{}")
	if code != 409 || data["code"] != "recordings_active" || data["count"] != float64(2) {
		t.Fatalf("blocked install = %d %v", code, data)
	}
	code, _, _ = call(t, ts, "POST", "/api/update/stage", "{}")
	if code != 409 {
		t.Fatalf("blocked stage = %d", code)
	}

	*active = nil
	code, data, _ = call(t, ts, "POST", "/api/update/install", `{"force":true}`)
	if code != 200 || data["installed"] != true {
		t.Fatalf("forced install = %d %v", code, data)
	}
}

func TestAutoCheckSettingAndWhatsNewBootstrap(t *testing.T) {
	ts, srv, upd, _, hook := newUpdateTestServer(t)
	upd.StartAutoCheck()
	defer upd.StopAutoCheck()

	srv.SetWhatsNew(map[string]any{"version": "9.0.0", "previous_version": "8.2.7", "notes": "## Fresh"})
	code, data, _ := call(t, ts, "GET", "/api/bootstrap", "")
	if code != 200 {
		t.Fatalf("bootstrap = %d", code)
	}
	wn, ok := data["whats_new"].(map[string]any)
	if !ok || wn["version"] != "9.0.0" || wn["notes"] != "## Fresh" {
		t.Fatalf("whats_new = %v", data["whats_new"])
	}
	_, data, _ = call(t, ts, "GET", "/api/bootstrap", "")
	if data["whats_new"] != nil {
		t.Fatalf("whats_new shown twice: %v", data["whats_new"])
	}
	if upd.AutoCheckEnabled() != true {
		t.Fatal("auto check should start enabled")
	}
	code, data, _ = call(t, ts, "PUT", "/api/settings", `{"update_check_enabled":false}`)
	if code != 200 || *hook != true || upd.AutoCheckEnabled() != false {
		t.Fatalf("settings hook = %d %v hook=%v auto=%v", code, data, *hook, upd.AutoCheckEnabled())
	}
}
