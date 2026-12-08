package agent

import (
	"context"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// processMemoryCounters is PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

const (
	// pidSystemIdle and pidSystem have no command line to read, so failing to
	// open them is expected and not reported as unreadable.
	pidSystemIdle = 0
	pidSystem     = 4
	// maxCommandLineQuery bounds the buffer allocated for one command line.
	maxCommandLineQuery = 1 << 20
	filetimeTicksPerSec = 10_000_000
)

// platformProcesses needs no elevation. It opens every process with
// PROCESS_QUERY_LIMITED_INFORMATION only, so it can never signal or modify one.
func platformProcesses(ctx context.Context) ([]snapshotProcess, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("create process snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)

	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snap, &entry); err != nil {
		return nil, fmt.Errorf("read first process entry: %w", err)
	}
	now := time.Now()
	users := map[string]string{}
	var out []snapshotProcess
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out = append(out, readWindowsProcess(entry, now, users))
		if err := windows.Process32Next(snap, &entry); err != nil {
			if err == windows.ERROR_NO_MORE_FILES {
				return out, nil
			}
			return nil, fmt.Errorf("read next process entry: %w", err)
		}
	}
}

func readWindowsProcess(entry windows.ProcessEntry32, now time.Time, users map[string]string) snapshotProcess {
	p := snapshotProcess{
		PID:  int(entry.ProcessID),
		PPID: int(entry.ParentProcessID),
		Name: windows.UTF16ToString(entry.ExeFile[:]),
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
	if err != nil {
		p.Unreadable = p.PID != pidSystemIdle && p.PID != pidSystem
		return p
	}
	defer windows.CloseHandle(h)

	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err == nil {
		cpu := float64(filetimeTicks(kernel)+filetimeTicks(user)) / filetimeTicksPerSec
		p.CPUSeconds = &cpu
		var elapsed uint64
		if started := time.Unix(0, created.Nanoseconds()); now.After(started) {
			elapsed = uint64(now.Sub(started) / time.Second)
		}
		p.ElapsedSeconds = &elapsed
	}
	if rss, ok := workingSet(h); ok {
		p.RSSBytes = &rss
	}
	p.User = tokenUser(h, users)
	if command, err := commandLine(h); err == nil {
		p.Command = command
	} else {
		p.Unreadable = true
	}
	return p
}

func filetimeTicks(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func workingSet(h windows.Handle) (uint64, bool) {
	counters := processMemoryCounters{Cb: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	if ret, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&counters)), uintptr(counters.Cb)); ret == 0 {
		return 0, false
	}
	return uint64(counters.WorkingSetSize), true
}

// tokenUser returns DOMAIN\name, or "" when the token or the account lookup
// is not available. Lookups are cached per SID for one snapshot.
func tokenUser(h windows.Handle, cache map[string]string) string {
	var token windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); err != nil {
		return ""
	}
	defer token.Close()
	tu, err := token.GetTokenUser()
	if err != nil {
		return ""
	}
	sid := tu.User.Sid
	key := sid.String()
	if name, ok := cache[key]; ok {
		return name
	}
	name := ""
	if account, domain, _, err := sid.LookupAccount(""); err == nil {
		name = account
		if domain != "" {
			name = domain + `\` + account
		}
	}
	cache[key] = name
	return name
}

// commandLine reads the command line with ProcessCommandLineInformation
// (Windows 8.1 and later), cut to processCommandScanBytes.
func commandLine(h windows.Handle) (string, error) {
	var needed uint32
	// The first call only reports the required size.
	_ = windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, nil, 0, &needed)
	if needed == 0 || needed > maxCommandLineQuery {
		return "", fmt.Errorf("command line size %d is not usable", needed)
	}
	// uint64 backing keeps the buffer aligned for the UNICODE_STRING pointer.
	buf := make([]uint64, (needed+7)/8)
	if err := windows.NtQueryInformationProcess(h, windows.ProcessCommandLineInformation, unsafe.Pointer(&buf[0]), needed, &needed); err != nil {
		return "", err
	}
	us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
	command, _ := truncateCommand(us.String(), processCommandScanBytes)
	return command, nil
}
