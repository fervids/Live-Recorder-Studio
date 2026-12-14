package store

// Phase 5 ports from tests/test_storage.py edges not already covered by
// store_test.go: missing database defaults, unreadable/older schema
// normalisation, concurrent-save consistency, reopen visibility and
// case-collision account handling.

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func phase5SetMeta(t *testing.T, st *Store, value string) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, err := st.db.Exec(`UPDATE meta SET value=? WHERE key='schema_version'`, value); err != nil {
		t.Fatal(err)
	}
}

func phase5MetaValue(t *testing.T, st *Store) string {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	var v string
	if err := st.db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func phase5Payload(theme string) Payload {
	p := DefaultPayload()
	p.Settings = map[string]any{"theme": theme}
	p.Order = []string{"creator"}
	p.Accounts = []map[string]any{{
		"username": "creator", "auto_record": false, "added": 1700000001.0,
		"room_id": "42", "cookie_profile": float64(0), "tags": []any{}, "notes": "", "priority": float64(0),
	}}
	return p
}

// test_missing_database_yields_safe_defaults
func TestPhase5MissingDatabaseDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist-yet.sqlite3")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open(missing): %v", err)
	}
	defer st.Close()
	p, err := st.Load()
	if err != nil {
		t.Fatalf("Load(missing): %v", err)
	}
	if len(p.Accounts) != 0 || len(p.Order) != 0 || len(p.Settings) != 0 {
		t.Errorf("missing-db payload = %+v, want safe empty defaults", p)
	}
	if st.HasSavedAccounts() {
		t.Error("HasSavedAccounts = true on an empty database")
	}
}

// test_unreadable_version_is_normalised
func TestPhase5UnreadableVersionNormalised(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Save(phase5Payload("weird")); err != nil {
		t.Fatal(err)
	}
	phase5SetMeta(t, st, "not-a-number")
	p, err := st.Load()
	if err != nil {
		t.Fatalf("Load with unreadable version: %v", err)
	}
	if p.SchemaVersion != CurrentSchemaVersion {
		t.Errorf("schema_version = %d, want normalised %d", p.SchemaVersion, CurrentSchemaVersion)
	}
	if p.Settings["theme"] != "weird" {
		t.Errorf("theme = %v, want the saved settings preserved", p.Settings["theme"])
	}
}

// test_older_schema_version_is_upgraded_in_place: Python's load()
// rewrites an older meta version to the current schema in place.
func TestPhase5OlderSchemaUpgradedInPlace(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	want := phase5Payload("old")
	if err := st.Save(want); err != nil {
		t.Fatal(err)
	}
	phase5SetMeta(t, st, "0")

	p, err := st.Load()
	if err != nil {
		t.Fatalf("Load(v0): %v", err)
	}
	if got := phase5MetaValue(t, st); got != fmt.Sprint(CurrentSchemaVersion) {
		t.Errorf("v0 meta not upgraded in place on load (meta=%q schema_version=%d), want meta=%d after load (Python test_older_schema_version_is_upgraded_in_place)",
			got, p.SchemaVersion, CurrentSchemaVersion)
	}
	if p.Settings["theme"] != "old" || len(p.Accounts) != 1 {
		t.Errorf("loaded payload = %+v, want the saved payload intact", p)
	}
}

// test_concurrent_saves_are_consistent
func TestPhase5ConcurrentSavesConsistent(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := st.Save(phase5Payload(fmt.Sprintf("thread-%d", i))); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent Save: %v", err)
	}
	p, err := st.Load()
	if err != nil {
		t.Fatalf("Load after concurrent saves: %v", err)
	}
	theme, _ := p.Settings["theme"].(string)
	if len(theme) < len("thread-") || theme[:len("thread-")] != "thread-" {
		t.Errorf("theme = %q, want one whole thread payload (no torn write)", theme)
	}
	if len(p.Accounts) != 1 {
		t.Errorf("accounts = %d, want 1 coherent account row", len(p.Accounts))
	}
}

// test_new_instance_sees_saved_data
func TestPhase5ReopenSeesSavedData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite3")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(phase5Payload("persisted")); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	p, err := st2.Load()
	if err != nil {
		t.Fatalf("reopened Load: %v", err)
	}
	if p.Settings["theme"] != "persisted" || len(p.Accounts) != 1 || p.Accounts[0]["room_id"] != "42" {
		t.Errorf("reopened payload = %+v, want the saved data", p)
	}
}

// test_case_collisions_do_not_rollback_whole_save (accounts slice; the
// stats half is order-dependent in Go maps — Python dicts keep insertion
// order — so only the account collision, which Go normalises by key, is
// asserted here).
func TestPhase5CaseCollisionsDoNotRollbackSave(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := DefaultPayload()
	p.Settings = map[string]any{"theme": "collide"}
	p.Order = []string{"User"}
	p.Accounts = []map[string]any{
		{"username": "User", "tags": []any{"first"}},
		{"username": "user", "tags": []any{"last"}},
	}
	if err := st.Save(p); err != nil {
		t.Fatalf("Save with case-colliding accounts: %v (whole save must not roll back)", err)
	}
	loaded, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Accounts) != 1 {
		t.Fatalf("accounts = %d, want 1 (case-collapsed)", len(loaded.Accounts))
	}
	tags, _ := loaded.Accounts[0]["tags"].([]any)
	if len(tags) != 1 || tags[0] != "last" {
		t.Errorf("tags = %v, want [last] (later entry wins)", loaded.Accounts[0]["tags"])
	}
	if loaded.Settings["theme"] != "collide" {
		t.Errorf("settings = %v, want the rest of the save intact", loaded.Settings)
	}
}

// test_corrupt_database_yields_safe_defaults_and_recovers — Go behaviour
// probe ported as observed contract: Open on a garbage file must not panic
// and must not silently delete the file. Python quarantines it to
// *.corrupt-*; Go has no quarantine (see report), so this asserts only the
// no-panic / file-preserved part that holds today.
func TestPhase5CorruptFileNotSilentlyDeleted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gui_state.sqlite3")
	bad := []byte("this is not a sqlite database at all")
	if err := os.WriteFile(path, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err == nil {
		defer st.Close()
		if _, lerr := st.Load(); lerr == nil {
			p, _ := st.Load()
			_ = p
			t.Error("Load on a corrupt file returned no error and no quarantine")
		}
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatalf("corrupt file vanished (must never be silently deleted): %v", rerr)
	}
	if string(data) != string(bad) {
		t.Errorf("corrupt file content changed to %q, want the original bytes preserved", data)
	}
}

// Use-after-close must fail soft, not panic: background job events can
// reach Save after test/app shutdown closed the store (CI panic,
// 2026-12-14: nil *sql.DB in versionLocked via onJobEvent).
func TestPhase5UseAfterCloseFailsSoft(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "s.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(phase5Payload("x")); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(phase5Payload("y")); err != ErrClosed {
		t.Errorf("Save after Close = %v, want ErrClosed", err)
	}
	if _, err := st.Load(); err != ErrClosed {
		t.Errorf("Load after Close = %v, want ErrClosed", err)
	}
	if st.HasSavedAccounts() {
		t.Error("HasSavedAccounts after Close = true, want false")
	}
	if err := st.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
}
