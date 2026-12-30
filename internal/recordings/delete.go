package recordings

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DeleteResult mirrors the outcomes of AppState.delete_recording_file
// (state.py:4243, "deleted"/"pending") plus the route's 404/409 gates,
// which the Go Library folds into a single call (server.py:1707-1747).
type DeleteResult int

const (
	Deleted DeleteResult = iota
	Pending
	NotFound
	Active
)

func (d DeleteResult) String() string {
	switch d {
	case Deleted:
		return "deleted"
	case Pending:
		return "pending"
	case NotFound:
		return "not_found"
	case Active:
		return "active"
	default:
		return "unknown"
	}
}

// Delete ports the /api/recordings/delete flow (server.py:1707) around
// delete_recording_file: SafePath gate (missing/unsafe/pending → NotFound),
// .mp4 gate, active check (→ Active, file untouched), then unlinking the
// recording and its sidecars. Like the Python route, the on-disk sidecar
// is read first ({} when missing/malformed): the .json/.jpg go only when
// it actually describes this recording (SidecarPaths validation), so
// unrelated same-stem files survive. Scrub proxies always go.
//
// A locked main file queues a pending delete and returns Pending (the
// recording is hidden everywhere; RetryPendingDeletes finishes it). The
// error return is reserved and currently always nil: every Python outcome
// maps onto a DeleteResult.
func (l *Library) Delete(path string, isActive func(string) bool) (DeleteResult, error) {
	if strings.TrimSpace(path) == "" {
		return NotFound, nil
	}
	safe, ok := l.SafePath(path, true)
	if !ok || !strings.EqualFold(filepath.Ext(safe), ".mp4") {
		return NotFound, nil
	}
	if isActive != nil && isActive(safe) {
		return Active, nil
	}
	// Python reads the sidecar dict before the recheck (server.py:1715).
	sidecar := ReadSidecar(safe)
	// Python rechecks immediately before unlinking (server.py:1719).
	if isActive != nil && isActive(safe) {
		return Active, nil
	}
	return l.deleteRecordingFile(safe, &sidecar, 3*time.Second), nil
}

// deleteRecordingFile is AppState.delete_recording_file (state.py:4243)
// minus Python's before-unlink hook (no Go counterpart yet): retry-unlink
// the main file within syncTimeout; on failure queue a pending delete and
// return Pending. Otherwise drop any queued entry, retry-unlink each
// sidecar target briefly, and re-queue (with a fresh marker) if any remain
// — still returning Deleted, since the recording itself is gone.
func (l *Library) deleteRecordingFile(path string, sidecar *Sidecar, syncTimeout time.Duration) DeleteResult {
	targets := SidecarPaths(path, sidecar)
	if err := unlinkWithRetry(path, syncTimeout); err != nil {
		_ = l.MarkPendingDelete(path)
		return Pending
	}
	l.removePending(pendingKey(path))
	var remaining []string
	for _, target := range targets {
		if err := unlinkWithRetry(target, 400*time.Millisecond); err != nil {
			remaining = append(remaining, target)
		}
	}
	marker := PendingDeleteMarker(path)
	if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
		remaining = append(remaining, marker)
	}
	if len(remaining) > 0 {
		_ = l.MarkPendingDelete(path)
	} else {
		l.removeEmptyDirs(path)
	}
	return Deleted
}

// RetryPendingDeletes is one pass of retry_pending_deletes_once
// (state.py:4178) plus marker discovery (state.py:4158), which Python's
// reaper loop combines: candidates are the in-memory pending queue plus
// *.mp4.deleting markers found under the output folder (recursive) and
// the legacy app root (flat). Each candidate's sidecars are re-derived
// from the on-disk sidecar (validated ownership, as in Delete) — the Go
// pending store keeps no target list (Python's queue entries do; see
// pending.go), so a sidecar that failed unlinking but was already
// removed cannot be re-derived here. Completed candidates have their
// marker and queue entry cleared; the count cleared is returned.
func (l *Library) RetryPendingDeletes() int {
	if l == nil {
		return 0
	}
	candidates := map[string]string{} // pending key -> path spelling
	l.mu.Lock()
	for key := range l.pending {
		candidates[key] = key
	}
	l.mu.Unlock()
	for key, p := range l.discoverPendingMarkers() {
		candidates[key] = p // prefer the on-disk spelling
	}

	keys := make([]string, 0, len(candidates))
	for key := range candidates {
		keys = append(keys, key)
	}
	sort.Strings(keys) // deterministic; Python keeps insertion order

	removed := 0
	for _, key := range keys {
		path := candidates[key]
		sidecar := ReadSidecar(path)
		targets := SidecarPaths(path, &sidecar)
		remaining := false
		for _, target := range targets {
			clearReadonly(target)
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				remaining = true
			}
		}
		mainGone := true
		if lexistsPath(path) {
			clearReadonly(path)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				mainGone = false
			}
		}
		if !mainGone || remaining {
			l.addPending(key)
			continue
		}
		marker := PendingDeleteMarker(path)
		if err := os.Remove(marker); err != nil && !os.IsNotExist(err) {
			l.addPending(key)
			continue
		}
		_ = l.ClearPendingDelete(path)
		l.removeEmptyDirs(path)
		removed++
	}
	return removed
}

// discoverPendingMarkers mirrors _discover_pending_markers (state.py:4047):
// resolved recording path key -> recording, for every .mp4.deleting marker
// under the output folder (recursive) and the app root (flat).
func (l *Library) discoverPendingMarkers() map[string]string {
	found := map[string]string{}
	type baseSpec struct {
		dir       string
		recursive bool
	}
	bases := []baseSpec{{dir: l.outputFolder(), recursive: true}}
	if !pathEq(l.outputFolder(), l.appRootDir()) {
		bases = append(bases, baseSpec{dir: l.appRootDir(), recursive: false})
	}
	seenBases := map[string]struct{}{}
	for _, base := range bases {
		baseKey := pendingKey(base.dir)
		if _, dup := seenBases[baseKey]; dup {
			continue
		}
		seenBases[baseKey] = struct{}{}
		var markers []string
		if base.recursive {
			_ = filepath.WalkDir(base.dir, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					if d != nil && d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
				if !d.IsDir() && isPendingMarkerName(d.Name()) {
					markers = append(markers, p)
				}
				return nil
			})
		} else if des, err := os.ReadDir(base.dir); err == nil {
			for _, de := range des {
				if !de.IsDir() && isPendingMarkerName(de.Name()) {
					markers = append(markers, filepath.Join(base.dir, de.Name()))
				}
			}
		}
		for _, marker := range markers {
			recording := strings.TrimSuffix(marker, PendingDeleteMarkerSuffix)
			found[pendingKey(recording)] = recording
		}
	}
	return found
}

func isPendingMarkerName(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".mp4"+PendingDeleteMarkerSuffix)
}

func lexistsPath(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// unlinkWithRetry ports unlink_with_retry (state.py:631): ride out
// transient Windows sharing violations with backoff until the deadline; a
// missing file counts as success. The read-only attribute is cleared
// before each attempt (_clear_readonly, state.py:617).
func unlinkWithRetry(path string, timeout time.Duration) error {
	if timeout < 0 {
		timeout = 0
	}
	deadline := time.Now().Add(timeout)
	delay := 50 * time.Millisecond
	for {
		clearReadonly(path)
		err := os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(delay)
		delay = minDuration(time.Duration(float64(delay)*1.6), 300*time.Millisecond)
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func clearReadonly(path string) {
	st, err := os.Stat(path)
	if err != nil {
		return
	}
	mode := st.Mode()
	if mode&0o200 != 0 {
		return
	}
	_ = os.Chmod(path, mode|0o200)
}
