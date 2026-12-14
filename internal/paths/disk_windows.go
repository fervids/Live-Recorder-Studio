//go:build windows

package paths

import (
	"syscall"
	"unsafe"
)

// DiskUsage returns (free, total) bytes for the volume containing dir.
func DiskUsage(dir string) (uint64, uint64) {
	var freeAvailable, total, freeTotal uint64
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, 0
	}
	k32 := syscall.NewLazyDLL("kernel32.dll")
	proc := k32.NewProc("GetDiskFreeSpaceExW")
	r1, _, _ := proc.Call(uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&freeAvailable)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&freeTotal)))
	if r1 == 0 {
		return 0, 0
	}
	return freeAvailable, total
}
