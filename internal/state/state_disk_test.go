package state

import (
	"path/filepath"
	"testing"
)

// A recordings folder is created when the first recording starts, so neither
// it nor its parents have to exist when free space is checked. Reading that as
// 0 GB free blocked every recording.
func TestFreeSpaceForRecordingsFolderWithMissingParents(t *testing.T) {
	s := newTestState(t, nil)
	folder := filepath.Join(t.TempDir(), "missing", "recordings")
	s.ApplySettings(map[string]any{"output_dir": folder})

	if free, _ := diskFreeBytes(folder); free == 0 {
		t.Error("the recording disk gate sees 0 bytes free")
	}
	health := s.HealthPublic()
	if health["output_dir"] != folder {
		t.Fatalf("output_dir = %v, want %v", health["output_dir"], folder)
	}
	if health["free_bytes"] == uint64(0) || health["total_bytes"] == uint64(0) {
		t.Errorf("health reports free=%v total=%v", health["free_bytes"], health["total_bytes"])
	}
}
