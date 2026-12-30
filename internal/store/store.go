// Package store is the Go counterpart of src/gui/webapp/storage.py:
// the same SQLite schema (schema v1), the same payload mapping, the same
// transactional whole-state replacement. The Python app and the Go port
// read and write the identical database file.
package store

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const CurrentSchemaVersion = 1

// ErrClosed is returned by Load/Save after Close (late background saves
// racing shutdown must fail soft, not dereference a nil *sql.DB).
var ErrClosed = errors.New("store is closed")

var tableDDL = []string{
	`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS accounts (username TEXT PRIMARY KEY, sort_order INTEGER NOT NULL DEFAULT 0, payload TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS stats (username TEXT PRIMARY KEY, payload TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS sessions (id INTEGER PRIMARY KEY AUTOINCREMENT, payload TEXT NOT NULL)`,
}

// Payload is the canonical state shape shared with storage.py.
type Payload struct {
	SchemaVersion int
	Settings      map[string]any
	Order         []string
	Accounts      []map[string]any
	Stats         map[string]map[string]any
	SessionsLog   []map[string]any
}

type accRow struct {
	username string
	sort     int
	payload  string
}

func DefaultPayload() Payload {
	return Payload{
		SchemaVersion: CurrentSchemaVersion,
		Settings:      map[string]any{},
		Order:         []string{},
		Accounts:      []map[string]any{},
		Stats:         map[string]map[string]any{},
		SessionsLog:   []map[string]any{},
	}
}

var ErrSchemaTooNew = errors.New("state schema is newer than supported")
var ErrEmptyRefusal = errors.New("refusing to overwrite a non-empty state database with an empty payload")

type Store struct {
	mu            sync.Mutex
	path          string
	db            *sql.DB
	LastLoadError error
}

func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{path: path, db: db}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.createSchemaLocked(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) createSchemaLocked() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, ddl := range tableDDL {
		if _, err := tx.Exec(ddl); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	_, _ = tx.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES ('schema_version', ?)`, fmt.Sprint(CurrentSchemaVersion))
	_, _ = tx.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES ('order', '[]')`)
	if err := tx.Commit(); err != nil {
		return err
	}
	// Best-effort, mirrors storage.py.
	var mode string
	_ = s.db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode)
	_, _ = s.db.Exec(`PRAGMA synchronous=NORMAL`)
	_, _ = s.db.Exec(`PRAGMA busy_timeout=5000`)
	return nil
}

func decodeValue(text string, fallback any) any {
	if text == "" {
		return fallback
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(text))
	if err := dec.Decode(&v); err != nil {
		return fallback
	}
	return v
}

func encodeValue(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("%q", fmt.Sprint(v))
	}
	return strings.TrimRight(buf.String(), "\n")
}

func (s *Store) versionLocked() int {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	if err != nil {
		return CurrentSchemaVersion
	}
	n, err := atoiLoose(v)
	if err != nil {
		return CurrentSchemaVersion
	}
	return n
}

func atoiLoose(v string) (int, error) {
	var n int
	_, err := fmt.Sscan(strings.TrimSpace(v), &n)
	return n, err
}

// Load mirrors StateStorage.load/_read_payload.
func (s *Store) Load() (Payload, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func(err error) (Payload, error) {
		s.LastLoadError = err
		return DefaultPayload(), err
	}
	if s.db == nil {
		return fail(ErrClosed)
	}
	version := s.versionLocked()
	if version > CurrentSchemaVersion {
		return fail(fmt.Errorf("%w: %d > %d", ErrSchemaTooNew, version, CurrentSchemaVersion))
	}
	if version < CurrentSchemaVersion {
		// Python _upgrade(): migrate the marker forward in place during
		// load (v1 needs no structural changes); failures (read-only DB)
		// are tolerated and reading continues.
		_, _ = s.db.Exec(`UPDATE meta SET value=? WHERE key='schema_version'`, fmt.Sprint(CurrentSchemaVersion))
	}

	settings := map[string]any{}
	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return fail(err)
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err == nil {
			settings[k] = decodeValue(v, nil)
		}
	}
	rows.Close()
	// A read that stops early must fail the load: the next save rewrites every
	// table and would erase whatever was not read.
	if err := rows.Err(); err != nil {
		return fail(err)
	}

	var storedOrder []any
	var orderText string
	storedOrder = []any{}
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key='order'`).Scan(&orderText); err == nil {
		if dec := decodeValue(orderText, []any{}); true {
			if arr, ok := dec.([]any); ok {
				storedOrder = arr
			}
		}
	}

	type accRow struct {
		username string
		payload  map[string]any
	}
	var accRows []accRow
	arows, err := s.db.Query(`SELECT username, payload FROM accounts ORDER BY sort_order, username`)
	if err != nil {
		return fail(err)
	}
	for arows.Next() {
		var uname, p string
		if err := arows.Scan(&uname, &p); err != nil {
			continue
		}
		data, _ := decodeValue(p, map[string]any{}).(map[string]any)
		if data == nil {
			data = map[string]any{}
		}
		if _, ok := data["username"]; !ok {
			data["username"] = uname
		}
		accRows = append(accRows, accRow{uname, data})
	}
	arows.Close()
	if err := arows.Err(); err != nil {
		return fail(err)
	}

	byKey := map[string]map[string]any{}
	var byOrder []string
	for _, r := range accRows {
		key := strings.ToLower(fmt.Sprint(r.payload["username"]))
		if key == "" || key == "<nil>" {
			continue
		}
		if _, exists := byKey[key]; !exists {
			byKey[key] = r.payload
			byOrder = append(byOrder, key)
		}
	}
	ordered := []map[string]any{}
	seen := map[string]bool{}
	for _, n := range storedOrder {
		key := strings.ToLower(fmt.Sprint(n))
		if acc, ok := byKey[key]; ok && !seen[key] {
			ordered = append(ordered, acc)
			seen[key] = true
		}
	}
	for _, key := range byOrder {
		if !seen[key] {
			ordered = append(ordered, byKey[key])
			seen[key] = true
		}
	}
	order := make([]string, 0, len(ordered))
	for _, a := range ordered {
		order = append(order, strings.ToLower(fmt.Sprint(a["username"])))
	}

	stats := map[string]map[string]any{}
	srows, err := s.db.Query(`SELECT username, payload FROM stats`)
	if err != nil {
		return fail(err)
	}
	for srows.Next() {
		var uname, p string
		if err := srows.Scan(&uname, &p); err == nil {
			if data, ok := decodeValue(p, nil).(map[string]any); ok && data != nil {
				stats[strings.ToLower(uname)] = data
			}
		}
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return fail(err)
	}

	var sessions []map[string]any
	erows, err := s.db.Query(`SELECT payload FROM sessions ORDER BY id`)
	if err != nil {
		return fail(err)
	}
	for erows.Next() {
		var p string
		if err := erows.Scan(&p); err == nil {
			if data, ok := decodeValue(p, nil).(map[string]any); ok && data != nil {
				sessions = append(sessions, data)
			}
		}
	}
	erows.Close()
	if err := erows.Err(); err != nil {
		return fail(err)
	}
	if sessions == nil {
		sessions = []map[string]any{}
	}
	if ordered == nil {
		ordered = []map[string]any{}
	}

	s.LastLoadError = nil
	return Payload{
		SchemaVersion: version,
		Settings:      settings,
		Order:         order,
		Accounts:      ordered,
		Stats:         stats,
		SessionsLog:   sessions,
	}, nil
}

func (s *Store) hasRowsLocked() bool {
	for _, t := range []string{"settings", "accounts", "stats", "sessions"} {
		var one int
		if err := s.db.QueryRow(`SELECT 1 FROM ` + t + ` LIMIT 1`).Scan(&one); err == nil {
			return true
		}
	}
	return false
}

// HasSavedAccounts mirrors storage.has_saved_accounts.
func (s *Store) HasSavedAccounts() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	var one int
	return s.db.QueryRow(`SELECT 1 FROM accounts LIMIT 1`).Scan(&one) == nil
}

// Save mirrors StateStorage.save with allow_empty=false.
func (s *Store) Save(p Payload) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return ErrClosed
	}
	if p.SchemaVersion > CurrentSchemaVersion {
		return fmt.Errorf("%w: %d", ErrSchemaTooNew, p.SchemaVersion)
	}
	// Normalise order: lowercased, de-duplicated (like storage.save).
	normOrder := []string{}
	seen := map[string]bool{}
	for _, n := range p.Order {
		key := strings.ToLower(n)
		if !seen[key] {
			seen[key] = true
			normOrder = append(normOrder, key)
		}
	}
	position := map[string]int{}
	for i, n := range normOrder {
		position[n] = i
	}
	byKey := map[string]accRow{}
	var accKeys []string
	for idx, a := range p.Accounts {
		username := strings.ToLower(fmt.Sprint(a["username"]))
		if username == "" || username == "<nil>" {
			continue
		}
		sortOrder, ok := position[username]
		if !ok {
			sortOrder = len(normOrder) + idx
		}
		if _, exists := byKey[username]; !exists {
			accKeys = append(accKeys, username)
		}
		byKey[username] = accRow{username, sortOrder, encodeValue(a)}
	}
	statRows := map[string]string{}
	for k, v := range p.Stats {
		statRows[strings.ToLower(k)] = encodeValue(v)
	}
	settingRows := map[string]string{}
	for k, v := range p.Settings {
		settingRows[k] = encodeValue(v)
	}
	var sessionRows []string
	for _, e := range p.SessionsLog {
		sessionRows = append(sessionRows, encodeValue(e))
	}

	if len(byKey) == 0 && len(settingRows) == 0 && len(statRows) == 0 && len(sessionRows) == 0 && s.hasRowsLocked() {
		return ErrEmptyRefusal
	}

	delays := []time.Duration{50 * time.Millisecond, 150 * time.Millisecond}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		err := s.saveTxLocked(p.SchemaVersion, normOrder, byKey, accKeys, statRows, settingRows, sessionRows)
		if err == nil {
			return nil
		}
		lastErr = err
		if isBusyErr(err) && attempt < 2 {
			time.Sleep(delays[attempt])
			continue
		}
		return err
	}
	return lastErr
}

func (s *Store) saveTxLocked(payloadVersion int, normOrder []string, byKey map[string]accRow, accKeys []string, statRows, settingRows map[string]string, sessionRows []string) error {
	storedVersion := s.versionLocked()
	if storedVersion > CurrentSchemaVersion || payloadVersion > CurrentSchemaVersion {
		return fmt.Errorf("%w: stored=%d payload=%d", ErrSchemaTooNew, storedVersion, payloadVersion)
	}
	version := payloadVersion
	if storedVersion > version {
		version = storedVersion
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmts := []string{`DELETE FROM settings`, `DELETE FROM accounts`, `DELETE FROM stats`, `DELETE FROM sessions`}
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	for k, v := range settingRows {
		if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES (?, ?)`, k, v); err != nil {
			return err
		}
	}
	for _, key := range accKeys {
		r := byKey[key]
		if _, err := tx.Exec(`INSERT INTO accounts(username, sort_order, payload) VALUES (?, ?, ?)`, r.username, r.sort, r.payload); err != nil {
			return err
		}
	}
	for k, v := range statRows {
		if _, err := tx.Exec(`INSERT INTO stats(username, payload) VALUES (?, ?)`, k, v); err != nil {
			return err
		}
	}
	for _, p := range sessionRows {
		if _, err := tx.Exec(`INSERT INTO sessions(payload) VALUES (?)`, p); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('schema_version', ?)`, fmt.Sprint(version)); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES ('order', ?)`, encodeValue(normOrder)); err != nil {
		return err
	}
	return tx.Commit()
}

func isBusyErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "locked") || strings.Contains(msg, "busy")
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}
