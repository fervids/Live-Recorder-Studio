package recordings

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func existsPath(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestDeleteHappyPath(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	rec := filepath.Join(dir, "rec.mp4")
	writeFile(t, rec, "video")
	writeFile(t, filepath.Join(dir, "rec.json"), `{"file":"rec.mp4"}`)
	writeFile(t, filepath.Join(dir, "rec.jpg"), "jpg")
	writeFile(t, filepath.Join(dir, "rec.scrub-v3.mp4"), "scrub")
	writeFile(t, filepath.Join(dir, "rec.scrub-v2.mp4"), "legacy-scrub-v2")
	writeFile(t, filepath.Join(dir, "rec.scrub.mp4"), "legacy-scrub")
	writeFile(t, filepath.Join(dir, "rec.scrub.tmp.mp4"), "scrub-tmp")

	res, err := lib.Delete(rec, nil)
	if err != nil {
		t.Fatalf("Delete err = %v, want nil", err)
	}
	if res != Deleted {
		t.Fatalf("Delete = %v (%s), want Deleted", res, res)
	}
	for _, p := range []string{
		rec,
		filepath.Join(dir, "rec.json"),
		filepath.Join(dir, "rec.jpg"),
		filepath.Join(dir, "rec.scrub-v3.mp4"),
		filepath.Join(dir, "rec.scrub-v2.mp4"),
		filepath.Join(dir, "rec.scrub.mp4"),
		filepath.Join(dir, "rec.scrub.tmp.mp4"),
	} {
		if existsPath(p) {
			t.Fatalf("after Delete, %s still exists", p)
		}
	}
}

func TestDeleteActiveUntouched(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	rec := filepath.Join(dir, "rec.mp4")
	writeFile(t, rec, "video")
	writeFile(t, filepath.Join(dir, "rec.json"), `{"file":"rec.mp4"}`)

	res, err := lib.Delete(rec, func(string) bool { return true })
	if err != nil || res != Active {
		t.Fatalf("Delete(active) = %v,%v, want Active,nil", res, err)
	}
	if !existsPath(rec) || !existsPath(filepath.Join(dir, "rec.json")) {
		t.Fatal("active recording was touched")
	}
	// A predicate that says not-active lets the delete through.
	res, _ = lib.Delete(rec, func(string) bool { return false })
	if res != Deleted || existsPath(rec) {
		t.Fatalf("Delete(inactive) = %v exists=%v, want Deleted/gone", res, existsPath(rec))
	}
}

func TestDeleteNotFoundCases(t *testing.T) {
	lib, out, root := newTestLibrary(t)

	// Missing inside the output folder.
	if res, err := lib.Delete(filepath.Join(out, "creator1", "missing.mp4"), nil); res != NotFound || err != nil {
		t.Fatalf("Delete(missing) = %v,%v want NotFound,nil", res, err)
	}
	// Outside both roots.
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	writeFile(t, outside, "x")
	if res, _ := lib.Delete(outside, nil); res != NotFound {
		t.Fatalf("Delete(outside) = %v, want NotFound", res)
	}
	// Non-mp4 inside the output folder.
	notes := filepath.Join(out, "notes.txt")
	writeFile(t, notes, "x")
	if res, _ := lib.Delete(notes, nil); res != NotFound {
		t.Fatalf("Delete(.txt) = %v, want NotFound", res)
	}
	if !existsPath(notes) {
		t.Fatal("non-mp4 file was deleted")
	}
	// Empty.
	if res, _ := lib.Delete("", nil); res != NotFound {
		t.Fatalf("Delete(\"\") = %v, want NotFound", res)
	}
	_ = root
}

func TestDeletePendingWhenLockedAndRetry(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	rec := filepath.Join(dir, "rec.mp4")
	// A non-empty directory at the recording path makes every unlink fail
	// deterministically (a real Windows lock is not portable to force).
	if err := os.MkdirAll(filepath.Join(rec, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(rec, "inner", "payload"), "x")
	writeFile(t, filepath.Join(dir, "rec.json"), `{"file":"rec.mp4"}`)

	res := lib.deleteRecordingFile(rec, nil, 50*time.Millisecond)
	if res != Pending {
		t.Fatalf("deleteRecordingFile(locked) = %v, want Pending", res)
	}
	if !lib.IsPendingDelete(rec) {
		t.Fatal("locked delete did not queue a pending delete")
	}
	// Still blocked: the reaper clears nothing.
	if n := lib.RetryPendingDeletes(); n != 0 {
		t.Fatalf("RetryPendingDeletes(blocked) = %d, want 0", n)
	}
	// Release the "lock", then the reaper finishes: main target (the
	// directory) is gone by manual removal, sidecars and marker follow.
	if err := os.RemoveAll(rec); err != nil {
		t.Fatal(err)
	}
	if n := lib.RetryPendingDeletes(); n != 1 {
		t.Fatalf("RetryPendingDeletes(released) = %d, want 1", n)
	}
	if lib.IsPendingDelete(rec) || existsPath(PendingDeleteMarker(rec)) {
		t.Fatal("pending state remains after successful retry")
	}
	if existsPath(filepath.Join(dir, "rec.json")) {
		t.Fatal("sidecar survived the retry")
	}
	if n := lib.RetryPendingDeletes(); n != 0 {
		t.Fatalf("second RetryPendingDeletes = %d, want 0", n)
	}
}

func TestRetryPendingDeletesAfterManualRemoval(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	writeFile(t, rec, "video")

	if err := lib.MarkPendingDelete(rec); err != nil {
		t.Fatalf("MarkPendingDelete: %v", err)
	}
	// Pending hides the recording from List (state.py:3887).
	for _, e := range lib.List() {
		if e.Path == rec {
			t.Fatal("pending-delete recording listed")
		}
	}
	// The holder lets go: the file disappears behind the marker's back.
	if err := os.Remove(rec); err != nil {
		t.Fatal(err)
	}
	if n := lib.RetryPendingDeletes(); n != 1 {
		t.Fatalf("RetryPendingDeletes = %d, want 1", n)
	}
	if lib.IsPendingDelete(rec) {
		t.Fatal("still pending after retry")
	}
	if existsPath(PendingDeleteMarker(rec)) {
		t.Fatal("marker remains after retry")
	}
}

func TestRetryPendingDeletesDiscoversMarkers(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "rec.mp4")
	writeFile(t, rec, "video")
	// A marker from a previous session, with no in-memory entry.
	writeFile(t, PendingDeleteMarker(rec), "123\n")

	if n := lib.RetryPendingDeletes(); n != 1 {
		t.Fatalf("RetryPendingDeletes(marker only) = %d, want 1", n)
	}
	if existsPath(rec) || existsPath(PendingDeleteMarker(rec)) {
		t.Fatal("marker-discovered recording not fully deleted")
	}
}

func TestCleanupRetention(t *testing.T) {
	lib, out, root := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)

	// Stale by mtime, with valid sidecars.
	oldRec := filepath.Join(dir, "old.mp4")
	writeFile(t, oldRec, "x")
	writeFile(t, filepath.Join(dir, "old.json"), `{"file":"old.mp4"}`)
	writeFile(t, filepath.Join(dir, "old.jpg"), "x")
	writeFile(t, filepath.Join(dir, "old.scrub-v3.mp4"), "x")

	// Stale by mtime, sidecar does NOT describe it: the mp4 and scrub
	// proxy go, but the unproven .json/.jpg must survive (state.py:4382).
	oldUnproven := filepath.Join(dir, "old2.mp4")
	writeFile(t, oldUnproven, "x")
	writeFile(t, filepath.Join(dir, "old2.json"), `{"file":"someone-else.mp4"}`)
	writeFile(t, filepath.Join(dir, "old2.jpg"), "x")
	writeFile(t, filepath.Join(dir, "old2.scrub-v2.mp4"), "x")

	// Fresh by mtime but stale by a valid sidecar's recorded_at: deleted.
	oldBySidecar := filepath.Join(dir, "old3.mp4")
	writeFile(t, oldBySidecar, "x")
	recordedAt := float64(old.Unix())
	writeFile(t, filepath.Join(dir, "old3.json"),
		fmt.Sprintf(`{"file":"old3.mp4","recorded_at":%v}`, recordedAt))

	// Fresh recording: kept.
	fresh := filepath.Join(dir, "fresh.mp4")
	writeFile(t, fresh, "x")

	// Legacy app-root: TK_ expires, other user media never does.
	tkOld := filepath.Join(root, "TK_live_2020.mp4")
	writeFile(t, tkOld, "x")
	randomOld := filepath.Join(root, "holiday.mp4")
	writeFile(t, randomOld, "x")

	for _, p := range []string{oldRec, oldUnproven, tkOld, randomOld} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	// old3's mtime is fresh (just written); its age comes from recorded_at.

	// days=0 is a no-op.
	if n, err := lib.CleanupRetention(0); n != 0 || err != nil {
		t.Fatalf("CleanupRetention(0) = %d,%v want 0,nil", n, err)
	}
	if !existsPath(oldRec) {
		t.Fatal("days=0 deleted a recording")
	}
	if n, err := lib.CleanupRetention(-3); n != 0 || err != nil {
		t.Fatalf("CleanupRetention(-3) = %d,%v want 0,nil", n, err)
	}

	n, err := lib.CleanupRetention(1)
	if err != nil {
		t.Fatalf("CleanupRetention(1) err = %v", err)
	}
	// old, old2, old3, TK_ = 4.
	if n != 4 {
		t.Fatalf("CleanupRetention(1) deleted %d, want 4", n)
	}
	for _, p := range []string{oldRec, oldUnproven, oldBySidecar, tkOld} {
		if existsPath(p) {
			t.Fatalf("expired recording remains: %s", p)
		}
	}
	// Valid sidecars went with old; unproven ones stayed with old2.
	if existsPath(filepath.Join(dir, "old.json")) || existsPath(filepath.Join(dir, "old.jpg")) ||
		existsPath(filepath.Join(dir, "old.scrub-v3.mp4")) {
		t.Fatal("valid sidecars of old.mp4 survived retention")
	}
	if !existsPath(filepath.Join(dir, "old2.json")) || !existsPath(filepath.Join(dir, "old2.jpg")) {
		t.Fatal("unproven sidecars of old2.mp4 were removed")
	}
	if existsPath(filepath.Join(dir, "old2.scrub-v2.mp4")) {
		t.Fatal("scrub proxy of old2.mp4 survived retention")
	}
	if !existsPath(fresh) {
		t.Fatal("fresh recording was deleted")
	}
	if !existsPath(randomOld) {
		t.Fatal("non-TK_ legacy app-root media was expired")
	}
}

func TestCleanupRetentionSkipsUnprovenRootMP4(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	old := time.Now().Add(-10 * 24 * time.Hour)

	// Loose, unproven MP4 directly in the output root must survive.
	unproven := filepath.Join(out, "random-home-video.mp4")
	writeFile(t, unproven, "x")
	// App-named TK_ file and owned sidecar in the output root are still expired.
	tkRoot := filepath.Join(out, "TK_live_2020.mp4")
	writeFile(t, tkRoot, "x")
	owned := filepath.Join(out, "owned.mp4")
	writeFile(t, owned, "x")
	writeFile(t, filepath.Join(out, "owned.json"), `{"file":"owned.mp4"}`)
	// Creator subfolders keep deleting old unproven MP4s (existing behavior).
	sub := filepath.Join(out, "creator1", "old.mp4")
	writeFile(t, sub, "x")

	for _, p := range []string{unproven, tkRoot, owned, sub} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	n, err := lib.CleanupRetention(1)
	if err != nil {
		t.Fatalf("CleanupRetention err = %v", err)
	}
	if n != 3 {
		t.Fatalf("deleted %d, want 3", n)
	}
	if !existsPath(unproven) {
		t.Fatal("unproven loose root MP4 was deleted")
	}
	for _, p := range []string{tkRoot, owned, sub} {
		if existsPath(p) {
			t.Fatalf("expected expired recording remains: %s", p)
		}
	}
}

func TestCleanupRetentionSkipsActive(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	dir := filepath.Join(out, "creator1")
	old := time.Now().Add(-10 * 24 * time.Hour)

	activeRec := filepath.Join(dir, "live.mp4")
	writeFile(t, activeRec, "x")
	staleRec := filepath.Join(dir, "stale.mp4")
	writeFile(t, staleRec, "x")
	for _, p := range []string{activeRec, staleRec} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	isActive := func(p string) bool { return p == activeRec }
	n, err := lib.CleanupRetentionActive(1, isActive)
	if err != nil {
		t.Fatalf("CleanupRetentionActive err = %v", err)
	}
	if n != 1 {
		t.Fatalf("deleted %d, want 1 (active skipped)", n)
	}
	if !existsPath(activeRec) {
		t.Fatal("active recording was deleted by retention")
	}
	if existsPath(staleRec) {
		t.Fatal("stale recording survived retention")
	}
}

func TestDeleteResultString(t *testing.T) {
	want := map[DeleteResult]string{
		Deleted:  "deleted",
		Pending:  "pending",
		NotFound: "not_found",
		Active:   "active",
	}
	for res, s := range want {
		if res.String() != s {
			t.Errorf("DeleteResult(%d).String() = %q, want %q", int(res), res.String(), s)
		}
	}
}
