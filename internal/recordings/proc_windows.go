//go:build windows

package recordings

import "syscall"

// noWindowAttrs mirrors utils.no_window.kwargs (src/utils/no_window.py):
// suppress the console window a child ffmpeg/ffprobe would flash in a
// windowed build.
func noWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}

// hideDir sets the hidden attribute; Explorer ignores a leading dot.
func hideDir(dir string) {
	if p, err := syscall.UTF16PtrFromString(dir); err == nil {
		_ = syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_HIDDEN)
	}
}
