//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

const listeningOwnerScanTimeout = 5 * time.Second

type socketOwner struct {
	pid  int
	comm string
}

func platformListeningPorts() (proto.ListeningPortsResult, *proto.RPCError) {
	return collectLinuxListening("/proc", listeningOwnerScanTimeout)
}

// collectLinuxListening reads the socket tables under procRoot and maps each
// socket to its owner by scanning every process's fd directory. A process that
// cannot be inspected, or a scan that outruns scanTimeout, leaves owners unset
// and sets ProcessInfoIncomplete instead of failing the call.
func collectLinuxListening(procRoot string, scanTimeout time.Duration) (proto.ListeningPortsResult, *proto.RPCError) {
	var sockets []rawSocket
	for _, t := range []struct{ file, protocol string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		data, err := os.ReadFile(filepath.Join(procRoot, "net", t.file))
		if errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(t.file, "6") {
			continue
		}
		if err != nil {
			return proto.ListeningPortsResult{}, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("read %s: %v", t.file, err)}
		}
		parsed, err := parseProcNet(string(data), t.protocol)
		if err != nil {
			return proto.ListeningPortsResult{}, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
		}
		sockets = append(sockets, parsed...)
	}

	wanted := make(map[uint64]bool, len(sockets))
	for _, s := range sockets {
		wanted[s.Inode] = true
	}
	owners, incomplete := scanSocketOwners(procRoot, wanted, time.Now().Add(scanTimeout))

	result := proto.ListeningPortsResult{Ports: make([]proto.ListeningPort, 0, len(sockets)), ProcessInfoIncomplete: incomplete}
	for _, s := range sockets {
		port := proto.ListeningPort{Protocol: s.Protocol, LocalAddress: s.Addr.String(), Port: s.Port}
		if o, ok := owners[s.Inode]; ok {
			pid := o.pid
			port.PID, port.Process = &pid, o.comm
		}
		result.Ports = append(result.Ports, port)
	}
	return result, nil
}

// scanSocketOwners walks processes in ascending pid order, so a socket shared
// by several processes belongs to the lowest pid.
func scanSocketOwners(procRoot string, wanted map[uint64]bool, deadline time.Time) (map[uint64]socketOwner, bool) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, true
	}
	var pids []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() {
			pids = append(pids, pid)
		}
	}
	sort.Ints(pids)

	owners := map[uint64]socketOwner{}
	incomplete := false
	for _, pid := range pids {
		if time.Now().After(deadline) {
			return owners, true
		}
		dir := filepath.Join(procRoot, strconv.Itoa(pid))
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			// A process that exited during the scan is not a gap.
			if !errors.Is(err, fs.ErrNotExist) {
				incomplete = true
			}
			continue
		}
		var comm string
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(dir, "fd", fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := socketInode(target)
			if !ok || !wanted[inode] {
				continue
			}
			if _, taken := owners[inode]; taken {
				continue
			}
			if comm == "" {
				if data, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
					comm = strings.TrimSpace(string(data))
				}
			}
			owners[inode] = socketOwner{pid: pid, comm: comm}
		}
	}
	return owners, incomplete
}

func socketInode(link string) (uint64, bool) {
	rest, ok := strings.CutPrefix(link, "socket:[")
	if !ok {
		return 0, false
	}
	inode, err := strconv.ParseUint(strings.TrimSuffix(rest, "]"), 10, 64)
	return inode, err == nil
}
