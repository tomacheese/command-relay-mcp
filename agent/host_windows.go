package agent

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGetTickCount64       = kernel32.NewProc("GetTickCount64")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
)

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

// platformHostOverview needs no elevation: every call below works for a
// standard user and for LocalSystem.
func platformHostOverview() (proto.HostOverviewResult, *proto.RPCError) {
	version := windows.RtlGetVersion()
	uptime := uptimeSeconds(tickCount64())
	result := proto.HostOverviewResult{
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		OSName:        windowsOSName(version.BuildNumber, version.ProductType),
		OSVersion:     fmt.Sprintf("%d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber),
		UptimeSeconds: &uptime,
		Disks:         fixedDisks(),
	}
	if memory, ok := physicalMemory(); ok {
		result.Memory = &memory
	}
	return result, nil
}

func tickCount64() uint64 {
	milliseconds, _, _ := procGetTickCount64.Call()
	return uint64(milliseconds)
}

func physicalMemory() (proto.HostMemory, bool) {
	status := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if ret, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); ret == 0 {
		return proto.HostMemory{}, false
	}
	return proto.HostMemory{TotalBytes: status.TotalPhys, AvailableBytes: status.AvailPhys}, true
}

// fixedDisks lists the lettered fixed drives only: a network drive can block
// on an unresponsive server.
func fixedDisks() []proto.HostDisk {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var disks []proto.HostDisk
	for i := 0; i < 26; i++ {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil || !isFixedDrive(windows.GetDriveType(rootPtr)) {
			continue
		}
		var free, total uint64
		if err := windows.GetDiskFreeSpaceEx(rootPtr, &free, &total, nil); err != nil {
			continue
		}
		disks = append(disks, proto.HostDisk{Path: root, TotalBytes: total, FreeBytes: free})
	}
	return disks
}
