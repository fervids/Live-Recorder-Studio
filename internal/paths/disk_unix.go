//go:build !windows

package paths

import "syscall"

// DiskUsage returns (free, total) bytes for the volume containing dir.
func DiskUsage(dir string) (uint64, uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize)
}
