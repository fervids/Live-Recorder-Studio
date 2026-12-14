//go:build windows

package recordings

import "syscall"

// noWindowAttrs mirrors utils.no_window.kwargs (src/utils/no_window.py):
// suppress the console window a child ffmpeg/ffprobe would flash in a
// windowed build.
func noWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
