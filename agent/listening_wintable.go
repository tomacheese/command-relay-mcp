package agent

import (
	"encoding/binary"
	"fmt"
	"net/netip"
)

// winSocket is one row of a Windows owner-PID socket table.
type winSocket struct {
	Protocol string
	Addr     netip.Addr
	Port     int
	PID      uint32
}

// winRowLayout gives byte offsets inside one MIB_*ROW_OWNER_PID row. The
// local port sits in the low 16 bits of a DWORD in network byte order.
type winRowLayout struct {
	size, addrOff, addrLen, portOff, pidOff int
}

var (
	winLayoutTCP4 = winRowLayout{size: 24, addrOff: 4, addrLen: 4, portOff: 8, pidOff: 20}
	winLayoutTCP6 = winRowLayout{size: 56, addrOff: 0, addrLen: 16, portOff: 20, pidOff: 52}
	winLayoutUDP4 = winRowLayout{size: 12, addrOff: 0, addrLen: 4, portOff: 4, pidOff: 8}
	winLayoutUDP6 = winRowLayout{size: 28, addrOff: 0, addrLen: 16, portOff: 20, pidOff: 24}
)

// parseWinSocketTable decodes a GetExtendedTcpTable or GetExtendedUdpTable
// buffer: a DWORD row count followed by fixed-size rows.
func parseWinSocketTable(buf []byte, protocol string, l winRowLayout) ([]winSocket, error) {
	if len(buf) < 4 {
		return nil, fmt.Errorf("%s table is %d bytes, want at least 4", protocol, len(buf))
	}
	count := int(binary.LittleEndian.Uint32(buf))
	if need := 4 + count*l.size; len(buf) < need {
		return nil, fmt.Errorf("%s table claims %d rows of %d bytes but has %d bytes, want %d", protocol, count, l.size, len(buf), need)
	}
	out := make([]winSocket, 0, count)
	for i := 0; i < count; i++ {
		row := buf[4+i*l.size : 4+(i+1)*l.size]
		addr, _ := netip.AddrFromSlice(row[l.addrOff : l.addrOff+l.addrLen])
		out = append(out, winSocket{
			Protocol: protocol,
			Addr:     addr,
			Port:     int(row[l.portOff])<<8 | int(row[l.portOff+1]),
			PID:      binary.LittleEndian.Uint32(row[l.pidOff:]),
		})
	}
	return out, nil
}
