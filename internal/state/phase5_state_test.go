package state

// Phase 5 ports from tests/test_state_recovery.py (storage-status slice;
// the .bak snapshot/recovery itself has no Go counterpart — New() documents
// ".bak recovery" as a Python-side concern not ported, and State.Shutdown
// writes no .bak), tests/test_audit_regressions.py (future-schema save
// refusal), tests/test_state.py (log truncation, account-event stream
// omission, output-folder tolerance) and tests/test_links.py (ParseInput).

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/store"
	"github.com/fervids/Live-Recorder-Studio/internal/tiktok"
)

// Raw-sqlite helpers (the modernc driver is registered via internal/store).
func phase5SetMeta(t *testing.T, path, value string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`UPDATE meta SET value=? WHERE key='schema_version'`, value); err != nil {
		t.Fatal(err)
	}
}

func phase5MetaVersionAndAccounts(t *testing.T, path string) (string, int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM accounts`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return version, count
}

// test_storage_status_without_load_error
func TestPhase5StorageStatusWithoutLoadError(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("creator")
	status := s.StorageStatus()
	if status["load_error"] != nil {
		t.Errorf("load_error = %v, want nil", status["load_error"])
	}
	if status["recovered_from_backup"] != false {
		t.Errorf("recovered_from_backup = %v, want false", status["recovered_from_backup"])
	}
	if status["accounts_on_disk"] != true {
		t.Errorf("accounts_on_disk = %v, want true after saving an account", status["accounts_on_disk"])
	}
}

// test_app_save_refuses_future_schema_without_losing_accounts
func TestPhase5SaveRefusesFutureSchemaWithoutLosingAccounts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "gui_state.sqlite3")

	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := store.DefaultPayload()
	p.Settings = map[string]any{"theme": "dark"}
	p.Order = []string{"creator"}
	p.Accounts = []map[string]any{{"username": "creator", "room_id": "1"}}
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	st.Close()
	phase5SetMeta(t, path, "99")

	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	dataDir := t.TempDir()
	s := New(st2, dataDir, filepath.Join(dataDir, "cookies.json"))
	if !s.LoadFailed() {
		t.Fatal("state over a v99 database loaded cleanly, want load failure")
	}
	s.Save() // must refuse (swallow) rather than overwrite the future schema

	version, count := phase5MetaVersionAndAccounts(t, path)
	if version != "99" {
		t.Errorf("schema_version = %q after refused save, want 99 untouched", version)
	}
	if count != 1 {
		t.Errorf("accounts on disk = %d, want 1 (no accounts lost)", count)
	}
	status := s.StorageStatus()
	if status["load_error"] == nil {
		t.Error("storage status load_error = nil, want the schema error surfaced")
	}
}

// test_log_event_message_is_truncated (broadcast copy, as in Python)
func TestPhase5LogBroadcastMessageTruncated(t *testing.T) {
	s := newTestState(t, nil)
	queue := s.Subscribe()
	t.Cleanup(func() { s.Unsubscribe(queue) })
	s.Log("info", strings.Repeat("x", 1000))
	select {
	case msg := <-queue:
		if msg["type"] != "log" {
			t.Fatalf("event type = %v, want log", msg["type"])
		}
		logEntry, _ := msg["log"].(map[string]any)
		entry, _ := msg["log"].(LogEntry)
		text, _ := logEntry["message"].(string)
		if text == "" {
			text = entry.Message
		}
		if n := len([]rune(text)); n > 500 {
			t.Errorf("broadcast log message = %d runes, want <= 500", n)
		}
		if text == "" {
			t.Fatalf("log payload shape unexpected: %v", msg["log"])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no log broadcast received")
	}
}

// test_account_events_omit_signed_stream_urls
func TestPhase5AccountEventsOmitSignedStreams(t *testing.T) {
	s := newTestState(t, nil)
	s.AddAccount("creator")
	s.mu.Lock()
	sheStreams := []tiktok.Stream{{Label: "SD", URL: "https://cdn/signed", Format: "flv"}}
	if acc, ok := s.accounts["creator"]; ok {
		acc.Streams = sheStreams
	}
	s.mu.Unlock()
	// Public HTTP payload keeps streams for the player.
	if pub := s.PublicAccount("creator"); pub == nil {
		t.Fatal("public account missing")
	} else if streams, _ := pub["streams"].([]tiktok.Stream); len(streams) != 1 {
		t.Fatalf("public streams = %v, want the signed stream kept for the player", pub["streams"])
	}

	queue := s.Subscribe()
	t.Cleanup(func() { s.Unsubscribe(queue) })
	s.SetAutoRecord("creator", true)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case msg := <-queue:
			if msg["type"] != "accounts" {
				continue
			}
			accts, _ := msg["accounts"].([]map[string]any)
			if len(accts) == 0 {
				t.Fatal("accounts event carried no accounts")
			}
			streams, _ := accts[0]["streams"].([]tiktok.Stream)
			rawStreams, _ := accts[0]["streams"].([]any)
			if len(streams) != 0 && len(rawStreams) != 0 {
				t.Fatalf("accounts event leaked signed streams: %v", accts[0]["streams"])
			}
			return
		case <-deadline:
			t.Fatal("no accounts broadcast received")
		}
	}
}

// test_output_folder_tolerates_invalid_setting
func TestPhase5OutputFolderToleratesInvalidSetting(t *testing.T) {
	s := newTestState(t, nil)
	s.Settings["output_dir"] = 12345
	folder := s.OutputFolder()
	want := DefaultSettings()["output_dir"].(string)
	if folder != want {
		t.Errorf("OutputFolder with numeric setting = %q, want default %q", folder, want)
	}
}

// tests/test_links.py pure ParseInput cases (the short-link redirect case
// needs network resolution and stays Python-side).
func TestPhase5ParseInputLinks(t *testing.T) {
	cases := []struct {
		in       string
		username string
		url      string
	}{
		{"alice_1", "alice_1", ""},
		{"@alice_1", "alice_1", ""},
		{"  bob.smith ", "bob.smith", ""},
		{"https://www.tiktok.com/@carol/live", "carol", "https://www.tiktok.com/@carol/live"},
		{"https://www.tiktok.com/@carol/live?lang=en", "carol", "https://www.tiktok.com/@carol/live?lang=en"},
		{"https://vm.tiktok.com/ABC123xyz/", "", "https://vm.tiktok.com/ABC123xyz/"},
		{"vt.tiktok.com/XYZ789/", "", "https://vt.tiktok.com/XYZ789/"},
	}
	for _, tc := range cases {
		username, url := ParseInput(tc.in)
		if username != tc.username || url != tc.url {
			t.Errorf("ParseInput(%q) = (%q, %q), want (%q, %q)", tc.in, username, url, tc.username, tc.url)
		}
	}
}

// test_finish_reports_zero_based_index_of_new_profile (state-level slice:
// AddCookieProfile appends; the new profile is the last, 0-based index).
func TestPhase5CookieProfileAppendZeroBased(t *testing.T) {
	s := newTestState(t, nil)
	if _, ok := s.AddCookieProfile("first", map[string]any{"sessionid": "a"}); !ok {
		t.Fatal("add first profile failed")
	}
	profiles, ok := s.AddCookieProfile("second", map[string]any{"sessionid": "b", "ttwid": "t"})
	if !ok || len(profiles) != 2 {
		t.Fatalf("add second = %v ok=%v, want 2 profiles", profiles, ok)
	}
	last := profiles[1]
	idx, isInt := last["index"].(int)
	if !isInt {
		if v, isI64 := last["index"].(int64); isI64 {
			idx, isInt = int(v), true
		}
	}
	if !isInt || idx != 1 {
		t.Errorf("new profile index = %v (%T), want 0-based index 1", last["index"], last["index"])
	}
	if last["name"] != "second" {
		t.Errorf("new profile name = %v, want second", last["name"])
	}
	// Assignment uses that same 0-based index.
	s.AddAccount("alice")
	if n := s.AssignCookieProfileToAll(1); n != 1 {
		t.Errorf("AssignCookieProfileToAll(1) = %d, want 1 account assigned", n)
	}
	if pub := s.PublicAccount("alice"); pub["cookie_profile"] != int64(1) {
		t.Errorf("account cookie_profile = %v, want 1", pub["cookie_profile"])
	}
}
