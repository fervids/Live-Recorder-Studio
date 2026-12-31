//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

func nativeMicaSupported() bool { return false }

// acquireInstanceLock takes an exclusive flock on <dataDir>/.instance.lock.
// A second launch on the same data dir does not acquire it (acquired=false)
// and must signal the first instance instead. The lock is released by the
// OS when the holder exits, including on crash.
func acquireInstanceLock(dataDir string) (release func(), acquired bool, err error) {
	f, err := os.OpenFile(filepath.Join(dataDir, ".instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false, nil // held by another instance
	}
	release = func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return release, true, nil
}
