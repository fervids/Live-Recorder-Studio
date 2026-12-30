package paths

import (
	"os"
	"path/filepath"
)

// DiskUsageForNewPath returns (free, total) bytes for the volume that would
// hold dir, which does not have to exist yet: it measures the nearest existing
// parent folder. It returns zeros when no parent exists, such as on a
// disconnected drive.
func DiskUsageForNewPath(dir string) (uint64, uint64) {
	for {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return DiskUsage(dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return 0, 0
		}
		dir = parent
	}
}
