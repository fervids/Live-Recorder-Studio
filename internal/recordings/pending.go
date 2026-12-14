package recordings

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/fervids/Live-Recorder-Studio/internal/paths"
)

// PendingDeleteMarker returns the deferred-delete marker path beside a
// recording (state.py:578): "<name>.mp4.deleting" in the same directory.
func PendingDeleteMarker(path string) string {
	return path + PendingDeleteMarkerSuffix
}

// IsPendingDeletePath reports whether a marker exists beside path
// (is_pending_delete_path, state.py:584; lexists semantics via Lstat).
func IsPendingDeletePath(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Lstat(PendingDeleteMarker(path))
	return err == nil
}

// pendingKey mirrors _pending_delete_key (state.py:4022): expanduser +
// resolve, so different spellings of one file share an entry.
func pendingKey(path string) string {
	return resolvePath(paths.UserPath(path))
}

func (l *Library) addPending(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending == nil {
		l.pending = map[string]struct{}{}
	}
	l.pending[key] = struct{}{}
}

func (l *Library) removePending(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.pending, key)
}

// IsPendingDelete mirrors AppState.is_pending_delete (state.py:4028): true
// when a disk marker exists beside path OR the path is in the in-memory
// deferred-delete queue.
func (l *Library) IsPendingDelete(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	if IsPendingDeletePath(path) {
		return true
	}
	if l == nil {
		return false
	}
	key := pendingKey(path)
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.pending[key]
	return ok
}

// MarkPendingDelete queues path for deferred deletion like
// _queue_pending_delete (state.py:4089): writes the "<unix seconds>\n"
// marker (skipped when the marker is a symlink; a write failure still
// records the in-memory entry and is returned as the error) and always
// records the resolved path in the in-memory set. The background reaper
// itself is not part of this package.
func (l *Library) MarkPendingDelete(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("recordings: empty path")
	}
	marker := PendingDeleteMarker(path)
	var werr error
	if st, err := os.Lstat(marker); err != nil || st.Mode()&os.ModeSymlink == 0 {
		werr = os.WriteFile(marker, []byte(fmt.Sprintf("%d\n", time.Now().Unix())), 0o644)
	}
	l.addPending(pendingKey(path))
	return werr
}

// ClearPendingDelete removes the disk marker and the in-memory entry
// (the completion step of retry_pending_deletes_once, state.py:4224-4234).
// A missing marker is not an error.
func (l *Library) ClearPendingDelete(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	l.removePending(pendingKey(path))
	if err := os.Remove(PendingDeleteMarker(path)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
