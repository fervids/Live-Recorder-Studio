//go:build windows

package ffconv

import "syscall"

func noWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
