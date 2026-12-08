package agent

import (
	"context"
	"fmt"
	"log"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

// NT information class numbers (SYSTEM_INFORMATION_CLASS and
// PROCESSINFOCLASS values).
const (
	systemProcessInformationClass      = 5
	systemProcessIDInformationClass    = 88
	processCommandLineInformationClass = 60
)

const (
	snapshotInitialBytes = 1 << 20
	snapshotMaxBytes     = 64 << 20
	imagePathMaxBytes    = 64 << 10
	commandLineMaxBytes  = 256 << 10
)

// systemProcessIDInformation is SYSTEM_PROCESS_ID_INFORMATION; x/sys does
// not define it.
type systemProcessIDInformation struct {
	ProcessID uintptr
	ImageName windows.NTUnicodeString
}

func listHostProcesses(ctx context.Context, name string, limit int) (HostProcessesResult, *proto.RPCError) {
	if strconv.IntSize != 64 {
		return HostProcessesResult{}, &proto.RPCError{Code: proto.ErrUnsupported, Message: "host_processes requires a 64-bit Agent"}
	}
	raw, err := snapshotProcesses()
	if err != nil {
		log.Printf("agent: host process snapshot failed: %v", err)
		return HostProcessesResult{}, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	all := make([]HostProcess, len(raw))
	for i, r := range raw {
		all[i] = r.toHostProcess()
	}
	res := selectHostProcesses(all, name, limit)

	drives := dosDeviceMap()
	for i := range res.Processes {
		if err := ctx.Err(); err != nil {
			return HostProcessesResult{}, &proto.RPCError{Code: proto.ErrTimeout, Message: err.Error()}
		}
		p := &res.Processes[i]
		if p.PID == 0 {
			continue
		}
		pid := uint32(p.PID)
		p.Path = limitPath(imagePath(pid, drives))
		p.Owner = processOwner(pid)
		if line, ok := processCommandLine(pid); ok {
			p.CommandLine, p.CommandLineTruncated = truncateCommandLine(line)
		}
	}
	return res, nil
}

func snapshotProcesses() ([]rawProcess, error) {
	size := snapshotInitialBytes
	for size <= snapshotMaxBytes {
		buf := make([]byte, size)
		var n uint32
		err := windows.NtQuerySystemInformation(systemProcessInformationClass, unsafe.Pointer(&buf[0]), uint32(len(buf)), &n)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			size *= 2
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("NtQuerySystemInformation(SystemProcessInformation): %w", err)
		}
		raw, perr := parseSystemProcessInfo(buf[:n], uint64(uintptr(unsafe.Pointer(&buf[0]))))
		runtime.KeepAlive(buf)
		return raw, perr
	}
	return nil, fmt.Errorf("process snapshot exceeds %d bytes", snapshotMaxBytes)
}

type dosDevice struct {
	device string
	drive  string
}

// dosDeviceMap maps NT device names such as \Device\HarddiskVolume3 to drive
// letters. A failure yields fewer entries, which only costs path detail.
func dosDeviceMap() []dosDevice {
	buf := make([]uint16, 512)
	n, err := windows.GetLogicalDriveStrings(uint32(len(buf)), &buf[0])
	if err != nil || n == 0 || int(n) > len(buf) {
		return nil
	}
	var out []dosDevice
	for _, drive := range splitMultiString(buf[:n]) {
		if len(drive) < 2 {
			continue
		}
		letter := drive[:2]
		letterPtr, err := windows.UTF16PtrFromString(letter)
		if err != nil {
			continue
		}
		target := make([]uint16, 1024)
		if _, err := windows.QueryDosDevice(letterPtr, &target[0], uint32(len(target))); err != nil {
			continue
		}
		out = append(out, dosDevice{device: windows.UTF16ToString(target), drive: letter})
	}
	return out
}

func imagePath(pid uint32, drives []dosDevice) string {
	maxLen := 1024
	for attempt := 0; attempt < 4 && maxLen <= imagePathMaxBytes; attempt++ {
		buf := make([]uint16, maxLen/2)
		info := systemProcessIDInformation{
			ProcessID: uintptr(pid),
			ImageName: windows.NTUnicodeString{MaximumLength: uint16(maxLen), Buffer: &buf[0]},
		}
		var n uint32
		err := windows.NtQuerySystemInformation(systemProcessIDInformationClass, unsafe.Pointer(&info), uint32(unsafe.Sizeof(info)), &n)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			maxLen = int(info.ImageName.MaximumLength)
			if maxLen == 0 {
				return ""
			}
			continue
		}
		if err != nil {
			return ""
		}
		nt := windows.UTF16ToString(buf[:info.ImageName.Length/2])
		runtime.KeepAlive(buf)
		return ntPathToDOS(nt, drives)
	}
	return ""
}

func ntPathToDOS(nt string, drives []dosDevice) string {
	for _, d := range drives {
		if len(nt) > len(d.device) && strings.EqualFold(nt[:len(d.device)], d.device) && nt[len(d.device)] == '\\' {
			return d.drive + nt[len(d.device):]
		}
	}
	return ""
}

func openLimited(pid uint32) (windows.Handle, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	return h, err == nil
}

func processOwner(pid uint32) string {
	h, ok := openLimited(pid)
	if !ok {
		return ""
	}
	defer windows.CloseHandle(h)
	var token windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &token); err != nil {
		return ""
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return ""
	}
	account, domain, _, err := user.User.Sid.LookupAccount("")
	if err != nil {
		return ""
	}
	if domain == "" {
		return account
	}
	return domain + `\` + account
}

func processCommandLine(pid uint32) (string, bool) {
	h, ok := openLimited(pid)
	if !ok {
		return "", false
	}
	defer windows.CloseHandle(h)
	size := 4096
	for size <= commandLineMaxBytes {
		buf := make([]uint16, size/2)
		var n uint32
		err := windows.NtQueryInformationProcess(h, processCommandLineInformationClass, unsafe.Pointer(&buf[0]), uint32(size), &n)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH || err == windows.STATUS_BUFFER_OVERFLOW || err == windows.STATUS_BUFFER_TOO_SMALL {
			size = max(size*2, int(n)+2)
			continue
		}
		if err != nil {
			return "", false
		}
		line := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0])).String()
		runtime.KeepAlive(buf)
		return line, line != ""
	}
	return "", false
}
