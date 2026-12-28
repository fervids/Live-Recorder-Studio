//go:build windows

package server

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// pickFolder opens the native Explorer folder picker (IFileOpenDialog with
// FOS_PICKFOLDERS) owned by this process's foreground window. It returns the
// selected folder, or cancelled=true when the user closes the dialog.
//
// The dialog is COM STA, so the goroutine is pinned to its OS thread for the
// whole call and the thread is uninitialized on the way out.
func pickFolder(initial string) (path string, cancelled bool, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	initErr := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	shouldUninit := false
	if initErr != nil {
		if errno, ok := initErr.(syscall.Errno); ok && uint32(errno) == 1 {
			// S_FALSE: COM was already initialized on this thread; balance it.
			shouldUninit = true
		} else if ok && uint32(errno) == 0x80010106 {
			// RPC_E_CHANGED_MODE: another library put this thread in an MTA.
			return "", false, fmt.Errorf("COM is initialized with an incompatible threading model")
		} else {
			return "", false, fmt.Errorf("could not initialize COM: %w", initErr)
		}
	} else {
		shouldUninit = true
	}
	if shouldUninit {
		defer windows.CoUninitialize()
	}

	var dialog unsafe.Pointer
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialog)),
		0,
		1, // CLSCTX_INPROC_SERVER
		uintptr(unsafe.Pointer(&iidIFileOpenDialog)),
		uintptr(unsafe.Pointer(&dialog)),
	)
	runtime.KeepAlive(&clsidFileOpenDialog)
	runtime.KeepAlive(&iidIFileOpenDialog)
	if hrFailed(hr) || dialog == nil {
		return "", false, fmt.Errorf("could not create the folder picker (0x%08X)", uint32(hr))
	}
	defer comRelease(dialog)

	var opts uint32
	if hr = comCall(dialog, 10, uintptr(unsafe.Pointer(&opts))); hrFailed(hr) {
		return "", false, fmt.Errorf("could not read folder picker options (0x%08X)", uint32(hr))
	}
	opts |= fosNoChangeDir | fosPickFolders | fosForceFileSystem | fosPathMustExist
	if hr = comCall(dialog, 9, uintptr(opts)); hrFailed(hr) {
		return "", false, fmt.Errorf("could not configure the folder picker (0x%08X)", uint32(hr))
	}

	if title, terr := windows.UTF16PtrFromString("Choose output folder"); terr == nil {
		_ = comCall(dialog, 17, uintptr(unsafe.Pointer(title)))
		runtime.KeepAlive(title)
	}
	setInitialFolder(dialog, initial)

	hr = comCall(dialog, 3, folderPickerOwner()) // IModalWindow::Show
	switch uint32(hr) {
	case errorCancelled, eAbort:
		return "", true, nil
	}
	if hrFailed(hr) {
		return "", false, fmt.Errorf("folder picker failed (0x%08X)", uint32(hr))
	}

	var item unsafe.Pointer
	if hr = comCall(dialog, 20, uintptr(unsafe.Pointer(&item))); hrFailed(hr) || item == nil {
		return "", false, fmt.Errorf("could not read the selected folder (0x%08X)", uint32(hr))
	}
	defer comRelease(item)

	var displayPtr unsafe.Pointer
	if hr = comCall(item, 5, sigdnFileSysPath, uintptr(unsafe.Pointer(&displayPtr))); hrFailed(hr) || displayPtr == nil {
		return "", false, fmt.Errorf("could not resolve the selected folder (0x%08X)", uint32(hr))
	}
	defer windows.CoTaskMemFree(displayPtr)
	selected := strings.TrimSpace(windows.UTF16PtrToString((*uint16)(displayPtr)))
	if selected == "" {
		return "", true, nil
	}
	return selected, false, nil
}

func setInitialFolder(dialog unsafe.Pointer, initial string) {
	initial = strings.TrimSpace(initial)
	if initial == "" {
		return
	}
	if st, err := os.Stat(initial); err != nil || !st.IsDir() {
		parent := filepath.Dir(initial)
		if parent == "" || parent == initial {
			return
		}
		if st, err := os.Stat(parent); err != nil || !st.IsDir() {
			return
		}
		initial = parent
	}
	ptr, err := windows.UTF16PtrFromString(initial)
	if err != nil {
		return
	}
	var item unsafe.Pointer
	hr, _, _ := procSHCreateItemFromParsingName.Call(
		uintptr(unsafe.Pointer(ptr)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&item)),
	)
	runtime.KeepAlive(ptr)
	runtime.KeepAlive(&iidIShellItem)
	if hrFailed(hr) || item == nil {
		return
	}
	defer comRelease(item)
	_ = comCall(dialog, 12, uintptr(item)) // IFileDialog::SetFolder
}

// folderPickerOwner prefers the current foreground window when it belongs to
// this app; otherwise it finds the first visible top-level window of this
// process so the picker is not stranded behind another window.
func folderPickerOwner() uintptr {
	if hwnd := windows.GetForegroundWindow(); hwnd != 0 {
		var pid uint32
		_, _ = windows.GetWindowThreadProcessId(hwnd, &pid)
		if pid == windows.GetCurrentProcessId() {
			return uintptr(hwnd)
		}
	}
	folderEnumMu.Lock()
	defer folderEnumMu.Unlock()
	folderEnumPID = windows.GetCurrentProcessId()
	folderEnumFound = 0
	_ = windows.EnumWindows(folderEnumCB, nil)
	found := folderEnumFound
	folderEnumPID = 0
	folderEnumFound = 0
	return found
}

var (
	folderEnumMu    sync.Mutex
	folderEnumPID   uint32
	folderEnumFound uintptr
	folderEnumCB    = windows.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		if folderEnumPID == 0 {
			return 1
		}
		var wp uint32
		_, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &wp)
		if wp != folderEnumPID || !windows.IsWindowVisible(windows.HWND(hwnd)) {
			return 1
		}
		folderEnumFound = hwnd
		return 0 // stop enumeration
	})
)

func comCall(obj unsafe.Pointer, index int, args ...uintptr) uintptr {
	if obj == nil {
		return ePointer
	}
	vtbl := *(*unsafe.Pointer)(obj)
	if vtbl == nil {
		return ePointer
	}
	fn := *(*uintptr)(unsafe.Add(vtbl, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return ePointer
	}
	callArgs := make([]uintptr, 0, len(args)+1)
	callArgs = append(callArgs, uintptr(obj))
	callArgs = append(callArgs, args...)
	r1, _, _ := syscall.SyscallN(fn, callArgs...)
	return r1
}

func comRelease(obj unsafe.Pointer) {
	if obj != nil {
		_ = comCall(obj, 2) // IUnknown::Release
	}
}

func hrFailed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

var (
	procCoCreateInstance            = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	procSHCreateItemFromParsingName = windows.NewLazySystemDLL("shell32.dll").NewProc("SHCreateItemFromParsingName")
)

type winGUID = windows.GUID

var (
	clsidFileOpenDialog = winGUID{
		Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = winGUID{
		Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	iidIShellItem = winGUID{
		Data1: 0x43826D1E, Data2: 0xE718, Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}
)

const (
	fosNoChangeDir     = 0x00000008
	fosPickFolders     = 0x00000020
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	sigdnFileSysPath   = 0x80058000
	errorCancelled     = 0x800704C7
	eAbort             = 0x80004004
	ePointer           = 0x80004003
)
