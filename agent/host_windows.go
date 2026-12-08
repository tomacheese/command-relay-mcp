//go:build windows

package agent

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// x/sys/windows has no GlobalMemoryStatusEx wrapper.
var procGlobalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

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

// collectHost fills the Windows values. There is no load average on Windows,
// and a source that fails leaves its field unset.
func collectHost(res *HostOverviewResult) {
	uptime := int64(windows.DurationSinceBoot() / time.Second)
	res.UptimeSeconds = &uptime

	if mem, ok := windowsMemory(); ok {
		res.Memory = &mem
	}
	res.Filesystems, res.FilesystemsIncomplete = collectFilesystems(windowsFixedDrives(), statWindowsVolume)
}

func windowsMemory() (HostMemory, bool) {
	status := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); r == 0 || status.TotalPhys == 0 {
		return HostMemory{}, false
	}
	available := status.AvailPhys
	return HostMemory{TotalBytes: status.TotalPhys, AvailableBytes: &available}, true
}

// windowsFixedDrives lists the drive roots (such as C:\) of fixed disks.
// Removable, optical and network drives are left out.
func windowsFixedDrives() []mountEntry {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var drives []mountEntry
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, err := windows.UTF16PtrFromString(root)
		if err != nil || windows.GetDriveType(p) != windows.DRIVE_FIXED {
			continue
		}
		drives = append(drives, mountEntry{Device: root, MountPoint: root})
	}
	return drives
}

// statWindowsVolume reads capacity and filesystem name in one probe so that
// both calls run under the filesystem deadline.
func statWindowsVolume(root string) (fsStat, error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return fsStat{}, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return fsStat{}, err
	}
	st := fsStat{Total: total, Free: free}
	name := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeInformation(p, nil, 0, nil, nil, nil, &name[0], uint32(len(name))); err == nil {
		st.FSType = windows.UTF16ToString(name)
	}
	return st, nil
}
