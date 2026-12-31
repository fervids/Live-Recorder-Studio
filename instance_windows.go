//go:build windows

package main

import (
	"fmt"
	"hash/fnv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procCreateMutexW      = kernel32.NewProc("CreateMutexW")
	procCloseHandle       = kernel32.NewProc("CloseHandle")
	errAlreadyExistsMutex = syscall.Errno(183) // ERROR_ALREADY_EXISTS
)

// nativeMicaSupported reports whether Windows draws Mica behind windows
// (Windows 11 22H2 and later).
func nativeMicaSupported() bool { return windows.RtlGetVersion().BuildNumber >= 22621 }

// acquireInstanceLock takes the named mutex unique to this data directory.
// A second launch on the same data dir does not acquire it (acquired=false)
// and must signal the first instance instead of opening a second window
// (and a second writer on the same SQLite database). The mutex is released
// by the OS when the holder exits, including on crash, so there is no
// stale-lock recovery problem.
func acquireInstanceLock(dataDir string) (release func(), acquired bool, err error) {
	name := instanceMutexName(dataDir)
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	h, _, callErr := procCreateMutexW.Call(0, 1, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return nil, false, fmt.Errorf("CreateMutexW: %w", callErr)
	}
	handle := h
	release = func() { _, _, _ = procCloseHandle.Call(handle) }
	if callErr == errAlreadyExistsMutex {
		release()
		return nil, false, nil
	}
	return release, true, nil
}

func instanceMutexName(dataDir string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(strings.ToLower(dataDir)))
	return fmt.Sprintf(`Local\TikTokLiveRecorderStudio-%x`, h.Sum64())
}
