package agent

import (
	"fmt"
	"path/filepath"
	"syscall"
	"unsafe"

	"command-relay-mcp/internal/proto"
	"golang.org/x/sys/windows"
)

const (
	winAFInet                   = 2
	winAFInet6                  = 23
	winTCPTableOwnerPIDListener = 3
	winUDPTableOwnerPID         = 1
	winSystemPID                = 4
	winTableAttempts            = 5
)

var (
	iphlpapi                = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTCPTable = iphlpapi.NewProc("GetExtendedTcpTable")
	procGetExtendedUDPTable = iphlpapi.NewProc("GetExtendedUdpTable")
)

func platformListeningPorts() (proto.ListeningPortsResult, *proto.RPCError) {
	specs := []struct {
		proc     *windows.LazyProc
		af       uint32
		class    uint32
		protocol string
		layout   winRowLayout
	}{
		{procGetExtendedTCPTable, winAFInet, winTCPTableOwnerPIDListener, "tcp", winLayoutTCP4},
		{procGetExtendedTCPTable, winAFInet6, winTCPTableOwnerPIDListener, "tcp", winLayoutTCP6},
		{procGetExtendedUDPTable, winAFInet, winUDPTableOwnerPID, "udp", winLayoutUDP4},
		{procGetExtendedUDPTable, winAFInet6, winUDPTableOwnerPID, "udp", winLayoutUDP6},
	}
	var sockets []winSocket
	for _, s := range specs {
		buf, err := getExtendedTable(s.proc, s.af, s.class)
		if err == nil {
			var rows []winSocket
			if rows, err = parseWinSocketTable(buf, s.protocol, s.layout); err == nil {
				sockets = append(sockets, rows...)
			}
		}
		if err != nil {
			return proto.ListeningPortsResult{}, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("%s table (family %d): %v", s.protocol, s.af, err)}
		}
	}

	result := proto.ListeningPortsResult{Ports: make([]proto.ListeningPort, 0, len(sockets))}
	names := map[uint32]string{}
	for _, s := range sockets {
		name, seen := names[s.PID]
		if !seen {
			var ok bool
			if name, ok = processImageBaseName(s.PID); !ok {
				result.ProcessInfoIncomplete = true
			}
			names[s.PID] = name
		}
		pid := int(s.PID)
		result.Ports = append(result.Ports, proto.ListeningPort{
			Protocol: s.Protocol, LocalAddress: s.Addr.String(), Port: s.Port, PID: &pid, Process: name,
		})
	}
	return result, nil
}

// getExtendedTable calls GetExtendedTcpTable or GetExtendedUdpTable, growing
// the buffer when the table changes size between the two calls.
func getExtendedTable(proc *windows.LazyProc, af, class uint32) ([]byte, error) {
	var buf []byte
	size := uint32(0)
	for attempt := 0; attempt < winTableAttempts; attempt++ {
		var first *byte
		if len(buf) > 0 {
			first = &buf[0]
		}
		r, _, _ := proc.Call(uintptr(unsafe.Pointer(first)), uintptr(unsafe.Pointer(&size)), 0, uintptr(af), uintptr(class), 0)
		switch errno := syscall.Errno(r); errno {
		case 0:
			return buf[:size], nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			buf = make([]byte, size)
		default:
			return nil, errno
		}
	}
	return nil, fmt.Errorf("table kept growing after %d attempts", winTableAttempts)
}

// processImageBaseName returns the executable's base name. PID 4 is always
// the kernel's System process, which cannot be opened.
func processImageBaseName(pid uint32) (string, bool) {
	if pid == winSystemPID {
		return "System", true
	}
	if pid == 0 {
		return "", false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", false
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", false
	}
	return filepath.Base(windows.UTF16ToString(buf[:size])), true
}
