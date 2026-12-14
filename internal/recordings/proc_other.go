//go:build !windows

package recordings

import "syscall"

// noWindowAttrs mirrors utils.no_window.kwargs (src/utils/no_window.py),
// which is a no-op off Windows.
func noWindowAttrs() *syscall.SysProcAttr { return nil }
