//go:build windows

package server

import (
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func revealCommandLine(path string) string {
	return `explorer.exe /select,"` + path + `"`
}

func revealSysProcAttr(cmdLine string) *syscall.SysProcAttr {
	// HideWindow passes SW_HIDE to Explorer, which opens an invisible window.
	return &syscall.SysProcAttr{CmdLine: cmdLine}
}

func revealInFolder(path string) {
	cmd := exec.Command("explorer.exe")
	// Explorer's /select, switch requires the quoted path immediately after the comma.
	cmd.SysProcAttr = revealSysProcAttr(revealCommandLine(path))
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
