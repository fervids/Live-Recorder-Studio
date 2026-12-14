//go:build windows

package videoedit

import "syscall"

// noWindowAttrs mirrors utils.no_window.kwargs (src/utils/no_window.py):
// suppress the console window a child ffmpeg/ffprobe would flash in a
// windowed build. Small local copy (recordings/ffconv keep their own).
func noWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
