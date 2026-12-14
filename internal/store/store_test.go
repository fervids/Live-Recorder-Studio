package store

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func copyFixture(t *testing.T) string {
	t.Helper()
	src := filepath.Join("testdata", "legacy_fixture.db")
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	dst := filepath.Join(t.TempDir(), "fixture.sqlite3")
	out, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	return dst
}

func TestLoadPythonFixture(t *testing.T) {
	st, err := Open(copyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if p.Settings["theme"] != "light" {
		t.Errorf("theme = %v, want light", p.Settings["theme"])
	}
	if p.Settings["poll_interval"] != float64(120) {
		t.Errorf("poll_interval = %v (%T), want 120", p.Settings["poll_interval"], p.Settings["poll_interval"])
	}
	if len(p.Order) != 2 || p.Order[0] != "bob" || p.Order[1] != "alice" {
		t.Errorf("order = %v, want [bob alice]", p.Order)
	}
	if len(p.Accounts) != 2 || p.Accounts[0]["username"] != "bob" || p.Accounts[1]["username"] != "alice" {
		t.Errorf("accounts = %v", p.Accounts)
	}
	stats := p.Stats["alice"]
	if stats == nil || stats["sessions"] != float64(2) {
		t.Errorf("stats alice = %v", stats)
	}
	if len(p.SessionsLog) != 1 || p.SessionsLog[0]["username"] != "alice" {
		t.Errorf("sessions = %v", p.SessionsLog)
	}
	if !st.HasSavedAccounts() {
		t.Error("HasSavedAccounts = false, want true")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite3")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := DefaultPayload()
	p.Settings = map[string]any{"theme": "dark", "poll_interval": float64(90), "jitter_cv": 0.35}
	p.Order = []string{"carol"}
	p.Accounts = []map[string]any{{
		"username": "carol", "auto_record": true, "added": 1700000002.0,
		"room_id": "999", "cookie_profile": float64(0), "tags": []any{"x"},
		"notes": "n", "priority": float64(3),
	}}
	p.Stats = map[string]map[string]any{"carol": {"samples": []any{}, "sessions": float64(1), "seconds": 2.5}}
	p.SessionsLog = []map[string]any{{"username": "carol", "seconds": float64(5)}}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Settings["theme"] != "dark" || got.Settings["poll_interval"] != float64(90) {
		t.Errorf("settings roundtrip = %v", got.Settings)
	}
	if len(got.Order) != 1 || got.Order[0] != "carol" {
		t.Errorf("order roundtrip = %v", got.Order)
	}
	if got.Accounts[0]["room_id"] != "999" {
		t.Errorf("account roundtrip = %v", got.Accounts[0])
	}
}

func TestSchemaTooNewRefused(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := DefaultPayload()
	p.Settings = map[string]any{"theme": "dark"}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	st.mu.Lock()
	_, err = st.db.Exec(`UPDATE meta SET value='99' WHERE key='schema_version'`)
	st.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Load(); !errors.Is(err, ErrSchemaTooNew) {
		t.Errorf("Load err = %v, want ErrSchemaTooNew", err)
	}
	if err := st.Save(p); !errors.Is(err, ErrSchemaTooNew) {
		t.Errorf("Save err = %v, want ErrSchemaTooNew", err)
	}
}

func TestEmptyPayloadRefused(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := DefaultPayload()
	p.Settings = map[string]any{"theme": "dark"}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(DefaultPayload()); !errors.Is(err, ErrEmptyRefusal) {
		t.Errorf("Save(empty) err = %v, want ErrEmptyRefusal", err)
	}
}
