//go:build windows

package server

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func revealInFolder(path string) {
	cmd := exec.Command("explorer", "/select,", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

func openPathDefault(path string) {
	verbPtr, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return
	}
	filePtr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	_ = windows.ShellExecute(0, verbPtr, filePtr, nil, nil, windows.SW_SHOW)
	var _ = unsafe.Pointer(nil)
}
