package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiskUsageForNewPathFindsVolumeOfMissingFolder(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{
		"existing":             base,
		"missing folder":       filepath.Join(base, "a"),
		"missing parents":      filepath.Join(base, "a", "b", "c"),
		"existing file":        file,
		"missing and relative": filepath.Join("no-such-parent", "no-such-folder"),
	} {
		if free, total := DiskUsageForNewPath(dir); free == 0 || total == 0 {
			t.Errorf("%s: free=%d total=%d, want the usage of the volume that would hold it", name, free, total)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "a")); !os.IsNotExist(err) {
		t.Error("checking disk usage must not create folders")
	}
}
