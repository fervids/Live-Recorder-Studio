package recordings

// Phase 5 ports from tests/test_fix_batch_r3.py (metadata probe defaults)
// and tests/test_delete_foolproof.py (read-only recording delete).

import (
	"os"
	"path/filepath"
	"testing"
)

// test_unresolvable_ffprobe_keeps_zero_defaults +
// test_failed_probe_keeps_fps_default_30
func TestPhase5MetadataDefaultsOnProbeFailure(t *testing.T) {
	mustFFmpeg(t) // ffprobe sibling normally rides along; probe failure is the point
	dir := t.TempDir()
	rec := filepath.Join(dir, "rec.mp4")
	writeFile(t, rec, "not a real mp4")

	unresolvable := New(func() string { return dir }, filepath.Join(t.TempDir(), "missing-ffmpeg-xyz.exe"))
	m := unresolvable.Metadata(rec)
	if m.Duration != 0 || m.FPS != 30 || m.Width != 0 || m.Height != 0 || m.Frames != 0 {
		t.Errorf("unresolvable-probe metadata = %+v, want zero defaults with fps 30", m)
	}

	failedProbe := New(func() string { return dir }, "ffmpeg")
	m2 := failedProbe.Metadata(rec)
	if m2.Duration != 0 || m2.FPS != 30 {
		t.Errorf("failed-probe metadata = %+v, want duration 0 / fps 30 defaults kept", m2)
	}
}

// test_delete_readonly_recording_succeeds
func TestPhase5DeleteReadonlyRecordingSucceeds(t *testing.T) {
	lib, out, _ := newTestLibrary(t)
	rec := filepath.Join(out, "creator1", "readonly.mp4")
	writeFile(t, rec, "video")
	if err := os.Chmod(rec, 0o444); err != nil {
		t.Skipf("chmod read-only unavailable: %v", err)
	}
	res, err := lib.Delete(rec, nil)
	if err != nil || res != Deleted {
		t.Fatalf("Delete(readonly) = %v,%v, want Deleted,nil", res, err)
	}
	if existsPath(rec) {
		t.Error("read-only recording still exists after delete")
	}
}
