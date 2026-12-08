package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

const procNetTCPSample = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0050 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 111 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0051 0100007F:C000 01 00000000:00000000 00:00000000 00000000     0        0 222 1 0000000000000000 100 0 0 10 0
   2: 00000000:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 333 1 0000000000000000 100 0 0 10 0
`

func TestParseProcNetTCPKeepsOnlyListeners(t *testing.T) {
	got, err := parseProcNet(procNetTCPSample, "tcp")
	if err != nil {
		t.Fatalf("parseProcNet: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d sockets, want 2: %+v", len(got), got)
	}
	if got[0].Addr.String() != "127.0.0.1" || got[0].Port != 80 || got[0].Inode != 111 || got[0].Protocol != "tcp" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Addr.String() != "0.0.0.0" || got[1].Port != 8080 || got[1].Inode != 333 {
		t.Errorf("second = %+v", got[1])
	}
}

func TestParseProcNetIPv6(t *testing.T) {
	text := "  sl  local_address rem_address st tx rx tr tm retr uid timeout inode\n" +
		"   0: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 0:0 0:0 0 0 0 444 1\n" +
		"   1: 00000000000000000000000000000000:0035 00000000000000000000000000000000:0000 0A 0:0 0:0 0 0 0 555 1\n"
	got, err := parseProcNet(text, "tcp")
	if err != nil {
		t.Fatalf("parseProcNet: %v", err)
	}
	if len(got) != 2 || got[0].Addr.String() != "::1" || got[0].Port != 8080 || got[1].Addr.String() != "::" || got[1].Port != 53 {
		t.Fatalf("got %+v", got)
	}
	// A real address word is printed in host order: fe80::1 is FE80 then 1.
	addr, _, err := parseProcNetEndpoint("000080FE000000000000000001000000:0001")
	if err != nil || addr.String() != "fe80::1" {
		t.Fatalf("fe80::1 decoded as %v, %v", addr, err)
	}
}

func TestParseProcNetUDPKeepsOnlyUnconnected(t *testing.T) {
	text := "  sl  local_address rem_address st tx rx tr tm retr uid timeout inode ref\n" +
		"  10: 0100007F:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 666 2\n" +
		"  11: 0100007F:0036 08080808:0035 01 00000000:00000000 00:00000000 00000000     0        0 777 2\n"
	got, err := parseProcNet(text, "udp")
	if err != nil {
		t.Fatalf("parseProcNet: %v", err)
	}
	if len(got) != 1 || got[0].Port != 53 || got[0].Inode != 666 || got[0].Protocol != "udp" {
		t.Fatalf("got %+v", got)
	}
}

func TestParseProcNetRejectsMalformedRows(t *testing.T) {
	_, err := parseProcNet("header\n 0: 0100007F:0050 00000000:0000 0A\n", "tcp")
	if want := "/proc/net tcp line 2 has 4 fields, want at least 10"; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	bad := "header\n 0: 0100007F:ZZZZ 00000000:0000 0A 0:0 0:0 0 0 0 1 1\n"
	if _, err := parseProcNet(bad, "tcp"); err == nil || !strings.Contains(err.Error(), "bad port") {
		t.Fatalf("err = %v, want bad port", err)
	}
}

func TestSortAndCap(t *testing.T) {
	ports := []proto.ListeningPort{
		{Protocol: "udp", LocalAddress: "0.0.0.0", Port: 53},
		{Protocol: "tcp", LocalAddress: "::", Port: 80},
		{Protocol: "tcp", LocalAddress: "0.0.0.0", Port: 80},
		{Protocol: "tcp", LocalAddress: "0.0.0.0", Port: 22},
	}
	got, truncated := sortAndCap(ports, 3)
	want := []string{"tcp/22/0.0.0.0", "tcp/80/0.0.0.0", "tcp/80/::"}
	if !truncated || len(got) != 3 {
		t.Fatalf("got %+v truncated=%v", got, truncated)
	}
	for i, p := range got {
		if id := p.Protocol + "/" + strconv.Itoa(p.Port) + "/" + p.LocalAddress; id != want[i] {
			t.Errorf("entry %d = %s, want %s", i, id, want[i])
		}
	}
}

func TestParseWinSocketTable(t *testing.T) {
	buf := make([]byte, 4+winLayoutTCP4.size)
	binary.LittleEndian.PutUint32(buf, 1)
	row := buf[4:]
	copy(row[4:8], []byte{10, 1, 2, 3})
	row[8], row[9] = 0x1F, 0x90
	binary.LittleEndian.PutUint32(row[20:], 4321)
	got, err := parseWinSocketTable(buf, "tcp", winLayoutTCP4)
	if err != nil {
		t.Fatalf("parseWinSocketTable: %v", err)
	}
	if len(got) != 1 || got[0].Addr.String() != "10.1.2.3" || got[0].Port != 8080 || got[0].PID != 4321 {
		t.Fatalf("got %+v", got)
	}

	buf6 := make([]byte, 4+winLayoutUDP6.size)
	binary.LittleEndian.PutUint32(buf6, 1)
	row6 := buf6[4:]
	row6[15] = 1
	row6[20], row6[21] = 0, 53
	binary.LittleEndian.PutUint32(row6[24:], 7)
	got, err = parseWinSocketTable(buf6, "udp", winLayoutUDP6)
	if err != nil || len(got) != 1 || got[0].Addr.String() != "::1" || got[0].Port != 53 || got[0].PID != 7 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestParseWinSocketTableRejectsShortBuffer(t *testing.T) {
	buf := make([]byte, 8)
	binary.LittleEndian.PutUint32(buf, 2)
	_, err := parseWinSocketTable(buf, "udp", winLayoutUDP4)
	if want := "udp table claims 2 rows of 12 bytes but has 8 bytes, want 28"; err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestListeningPortsHandlerSortsCapsAndFillsEmpty(t *testing.T) {
	old := collectListeningPorts
	t.Cleanup(func() { collectListeningPorts = old })

	collectListeningPorts = func() (proto.ListeningPortsResult, *proto.RPCError) {
		return proto.ListeningPortsResult{}, nil
	}
	res, rpcErr := NewNetworkHandlers().ListeningPorts(context.Background(), nil)
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	if data, _ := json.Marshal(res); string(data) != `{"ports":[],"truncated":false}` {
		t.Fatalf("empty result = %s", data)
	}

	collectListeningPorts = func() (proto.ListeningPortsResult, *proto.RPCError) {
		ports := make([]proto.ListeningPort, listeningPortsCap+1)
		for i := range ports {
			ports[i] = proto.ListeningPort{Protocol: "tcp", LocalAddress: "0.0.0.0", Port: i + 1}
		}
		return proto.ListeningPortsResult{Ports: ports}, nil
	}
	res, _ = NewNetworkHandlers().ListeningPorts(context.Background(), nil)
	got := res.(proto.ListeningPortsResult)
	if !got.Truncated || len(got.Ports) != listeningPortsCap {
		t.Fatalf("truncated=%v len=%d", got.Truncated, len(got.Ports))
	}
}
