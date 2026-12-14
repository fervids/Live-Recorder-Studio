package state

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// AtomicBackup mirrors atomic_backup/export_json: write the full payload
// snapshot as indented JSON atomically; return metadata for the handler.
func (s *State) AtomicBackup(path string) (map[string]any, error) {
	s.mu.Lock()
	payload := s.payloadLocked()
	accountsCount := len(payload.Accounts)
	s.mu.Unlock()

	doc := map[string]any{
		"schema_version": payload.SchemaVersion,
		"settings":       payload.Settings,
		"order":          payload.Order,
		"stats":          payload.Stats,
		"sessions_log":   payload.SessionsLog,
		"accounts":       payload.Accounts,
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, fmt.Errorf("backup snapshot is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	tmp := path + ".tmp-" + randomHexN(4)
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	return map[string]any{
		"path":           path,
		"bytes":          buf.Len(),
		"schema_version": payload.SchemaVersion,
		"accounts":       accountsCount,
	}, nil
}

func randomHexN(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(b)
}
