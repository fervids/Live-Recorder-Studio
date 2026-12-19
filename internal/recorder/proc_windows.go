//go:build windows

package recorder

import "syscall"

func noWindowAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{HideWindow: true}
}
