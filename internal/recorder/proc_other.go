//go:build !windows

package recorder

import "syscall"

func noWindowAttrs() *syscall.SysProcAttr { return nil }
