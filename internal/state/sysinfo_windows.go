//go:build windows

package state

import (
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func sysCPUModel() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, err := k.GetStringValue("ProcessorNameString")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

func sysPhysicalCores(logical int) int {
	return logical // refined below via processor info when available
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

var (
	kernel32GlobalMemory = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	kernel32TickCount64  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")
)

func sysRAMBytes() (total, available uint64) {
	var mem memoryStatusEx
	mem.Length = uint32(unsafe.Sizeof(mem))
	r1, _, _ := kernel32GlobalMemory.Call(uintptr(unsafe.Pointer(&mem)))
	if r1 == 0 {
		return 0, 0
	}
	return mem.TotalPhys, mem.AvailPhys
}

func sysUptimeSec() float64 {
	r1, _, _ := kernel32TickCount64.Call()
	return float64(r1) / 1000.0
}

type rtlOsVersionInfoExW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformID        uint32
	CSDVersion        [128]uint16
	ServicePackMajor  uint16
	ServicePackMinor  uint16
	SuiteMask         uint16
	ProductType       uint8
	Reserved          uint8
}

func windowsBuildNumber() (uint32, string) {
	var info rtlOsVersionInfoExW
	info.OSVersionInfoSize = uint32(unsafe.Sizeof(info))
	ntdll := windows.NewLazySystemDLL("ntdll.dll")
	rtlGetVersion := ntdll.NewProc("RtlGetVersion")
	r1, _, _ := rtlGetVersion.Call(uintptr(unsafe.Pointer(&info)))
	if r1 != 0 {
		return 0, ""
	}
	ver := strings.TrimSpace(strings.Join([]string{
		uitoa(info.MajorVersion), uitoa(info.MinorVersion), uitoa(info.BuildNumber),
	}, "."))
	return info.BuildNumber, ver
}

func uitoa(v uint32) string {
	if v == 0 {
		return "0"
	}
	var digits [10]byte
	i := len(digits)
	for v > 0 {
		i--
		digits[i] = byte('0' + v%10)
		v /= 10
	}
	return string(digits[i:])
}

var _ = runtime.NumCPU
