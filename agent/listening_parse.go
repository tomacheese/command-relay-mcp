package agent

import (
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"command-relay-mcp/internal/proto"
)

const listeningPortsCap = 2000

const procNetTCPListenState = "0A"

// rawSocket is one parsed /proc/net row before its owner is looked up.
type rawSocket struct {
	Protocol string
	Addr     netip.Addr
	Port     int
	Inode    uint64
}

// parseProcNet parses the text of /proc/net/{tcp,tcp6,udp,udp6}. TCP rows are
// kept only in the LISTEN state and UDP rows only when unconnected.
func parseProcNet(text, protocol string) ([]rawSocket, error) {
	var out []rawSocket
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 10 {
			return nil, fmt.Errorf("/proc/net %s line %d has %d fields, want at least 10", protocol, i+1, len(f))
		}
		keep := f[3] == procNetTCPListenState
		if protocol == "udp" {
			keep = isZeroEndpoint(f[2])
		}
		if !keep {
			continue
		}
		addr, port, err := parseProcNetEndpoint(f[1])
		if err != nil {
			return nil, fmt.Errorf("/proc/net %s line %d: %w", protocol, i+1, err)
		}
		inode, err := strconv.ParseUint(f[9], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("/proc/net %s line %d: inode %q: %w", protocol, i+1, f[9], err)
		}
		out = append(out, rawSocket{Protocol: protocol, Addr: addr, Port: port, Inode: inode})
	}
	return out, nil
}

func isZeroEndpoint(endpoint string) bool {
	addr, port, err := parseProcNetEndpoint(endpoint)
	return err == nil && addr.IsUnspecified() && port == 0
}

// parseProcNetEndpoint decodes "ADDRHEX:PORTHEX". The kernel prints each
// 32-bit word of the address in host byte order, so a little-endian host
// shows 127.0.0.1 as 0100007F.
func parseProcNetEndpoint(s string) (netip.Addr, int, error) {
	hexAddr, hexPort, ok := strings.Cut(s, ":")
	if !ok {
		return netip.Addr{}, 0, fmt.Errorf("endpoint %q has no port", s)
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return netip.Addr{}, 0, fmt.Errorf("endpoint %q: bad port: %w", s, err)
	}
	if len(hexAddr) != 8 && len(hexAddr) != 32 {
		return netip.Addr{}, 0, fmt.Errorf("endpoint %q: address must be 8 or 32 hex digits", s)
	}
	raw := make([]byte, 0, 16)
	for i := 0; i < len(hexAddr); i += 8 {
		word, err := strconv.ParseUint(hexAddr[i:i+8], 16, 32)
		if err != nil {
			return netip.Addr{}, 0, fmt.Errorf("endpoint %q: bad address: %w", s, err)
		}
		raw = append(raw, byte(word), byte(word>>8), byte(word>>16), byte(word>>24))
	}
	addr, _ := netip.AddrFromSlice(raw)
	return addr, int(port), nil
}

// sortAndCap orders ports by protocol, port and address and cuts the list to
// the cap.
func sortAndCap(ports []proto.ListeningPort, limit int) ([]proto.ListeningPort, bool) {
	sort.SliceStable(ports, func(i, j int) bool {
		a, b := ports[i], ports[j]
		if a.Protocol != b.Protocol {
			return a.Protocol < b.Protocol
		}
		if a.Port != b.Port {
			return a.Port < b.Port
		}
		return a.LocalAddress < b.LocalAddress
	})
	if len(ports) > limit {
		return ports[:limit], true
	}
	return ports, false
}
