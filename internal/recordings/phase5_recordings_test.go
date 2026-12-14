package recordings

// Phase 5 ports from tests/test_hunt_state.py (unrelated sidecar must not
// delete a fresh video), tests/test_phase2_server_fixes.py (delete
// rechecks active before unlink; delete removes only owned sidecars) and
// tests/test_state.py retention sidecar preference edges.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// test_unrelated_sidecar_recorded_at_cannot_delete_a_fresh_video
func TestPhase5RetentionUnrelatedSidecarCannotDeleteFreshVideo(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	video := filepath.Join(out, "old.mp4")
	writeFile(t, video, "mp4")
	sidecar := filepath.Join(out, "old.json")
	old := float64(time.Now().Add(-30 * 24 * time.Hour).Unix())
	writeFile(t, sidecar, fmt.Sprintf(`{"file":"personal-notes","recorded_at":%v}`, old))

	n, err := lib.CleanupRetention(1)
	if err != nil {
		t.Fatalf("CleanupRetention: %v", err)
	}
	if n != 0 {
		t.Errorf("deleted = %d, want 0 (an unrelated sidecar must not age a fresh video)", n)
	}
	if !existsPath(video) {
		t.Error("fresh video deleted by an unrelated sidecar's recorded_at")
	}
	if !existsPath(sidecar) {
		t.Error("unrelated user sidecar was removed")
	}
}

// Future recorded_at is implausible and must be ignored (age falls back to
// the fresh mtime): a valid sidecar claiming the future cannot delete either.
func TestPhase5RetentionFutureRecordedAtIgnored(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	video := filepath.Join(out, "fresh.mp4")
	writeFile(t, video, "mp4")
	future := float64(time.Now().Add(30 * 24 * time.Hour).Unix())
	writeFile(t, filepath.Join(out, "fresh.json"),
		fmt.Sprintf(`{"file":"fresh.mp4","recorded_at":%v}`, future))

	n, err := lib.CleanupRetention(1)
	if err != nil {
		t.Fatalf("CleanupRetention: %v", err)
	}
	if n != 0 || !existsPath(video) {
		t.Errorf("deleted = %d exists=%v, want 0/true (future recorded_at ignored)", n, existsPath(video))
	}
}

// test_delete_rechecks_immediately_before_unlink
func TestPhase5DeleteRechecksActiveBeforeUnlink(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	video := filepath.Join(out, "creator1", "TK_active_recheck.mp4")
	writeFile(t, video, "video")

	calls := 0
	isActive := func(string) bool {
		calls++
		return calls >= 2 // first check clear, second (pre-unlink) active
	}
	res, err := lib.Delete(video, isActive)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if res != Active {
		t.Errorf("Delete = %v, want Active (409 in HTTP terms) after the pre-unlink recheck", res)
	}
	if calls != 2 {
		t.Errorf("isActive calls = %d, want 2 (initial + immediately-before-unlink)", calls)
	}
	if !existsPath(video) {
		t.Error("video deleted despite becoming active before unlink")
	}
}

// test_delete_removes_only_owned_sidecars (unproven sidecars survive)
func TestPhase5DeleteRemovesOnlyOwnedSidecars(t *testing.T) {
	lib, out, _ := newTestLibrary(t)

	// Owned sidecar (file names this recording): everything goes.
	owned := filepath.Join(out, "creator1", "owned.mp4")
	writeFile(t, owned, "video")
	writeFile(t, filepath.Join(out, "creator1", "owned.json"), `{"file":"owned.mp4"}`)
	writeFile(t, filepath.Join(out, "creator1", "owned.jpg"), "jpg")
	if res, err := lib.Delete(owned, nil); err != nil || res != Deleted {
		t.Fatalf("Delete(owned) = %v,%v, want Deleted,nil", res, err)
	}
	for _, p := range []string{owned,
		filepath.Join(out, "creator1", "owned.json"),
		filepath.Join(out, "creator1", "owned.jpg")} {
		if existsPath(p) {
			t.Errorf("owned sidecar %s survived delete", p)
		}
	}

	// Unproven sidecars (missing/empty/malformed/wrong-file): Python's
	// server delete preserves the .json AND the .jpg thumbnail — only a
	// sidecar whose "file" names the recording is deleted with it.
	for i, content := range []string{"", "not json", "[]", "{}", `{"file":"other.mp4"}`} {
		name := fmt.Sprintf("unrelated%d.mp4", i)
		video := filepath.Join(out, "creator1", name)
		sidecar := filepath.Join(out, "creator1", fmt.Sprintf("unrelated%d.json", i))
		thumb := filepath.Join(out, "creator1", fmt.Sprintf("unrelated%d.jpg", i))
		writeFile(t, video, "video")
		writeFile(t, sidecar, content)
		writeFile(t, thumb, "jpg")
		if _, err := lib.Delete(video, nil); err != nil {
			t.Fatalf("Delete(%s): %v", name, err)
		}
		if existsPath(video) {
			t.Fatalf("case %d (%q): recording itself still exists", i, content)
		}
		if !existsPath(sidecar) || !existsPath(thumb) {
			t.Errorf("Delete removed unproven sidecar/thumb for content %q (sidecar exists=%v thumb exists=%v), want both preserved (Python test_delete_removes_only_owned_sidecars)",
				content, existsPath(sidecar), existsPath(thumb))
		}
	}
}

// test_retention_prefers_sidecar_recorded_at is covered for the delete side
// by TestCleanupRetention (old3); this pins the non-deletion inverse: a
// fresh recorded_at protects an old-mtime file (valid sidecar wins).
func TestPhase5RetentionFreshRecordedAtProtectsOldMtime(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	video := filepath.Join(out, "creator1", "recent.mp4")
	writeFile(t, video, "x")
	now := time.Now()
	old := now.Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(video, old, old); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(out, "creator1", "recent.json"),
		fmt.Sprintf(`{"file":"recent.mp4","recorded_at":%v}`, float64(now.Unix())))

	n, err := lib.CleanupRetention(1)
	if err != nil {
		t.Fatalf("CleanupRetention: %v", err)
	}
	if n != 0 || !existsPath(video) {
		t.Errorf("deleted = %d exists=%v, want 0/true (fresh valid recorded_at wins over old mtime)", n, existsPath(video))
	}
}
