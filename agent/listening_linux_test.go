//go:build linux

package agent

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func writeProcFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlinkFD(t *testing.T, proc string, pid int, fd, target string) {
	t.Helper()
	dir := filepath.Join(proc, strconv.Itoa(pid), "fd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, fd)); err != nil {
		t.Fatal(err)
	}
}

func fakeProc(t *testing.T) string {
	t.Helper()
	proc := t.TempDir()
	writeProcFile(t, filepath.Join(proc, "net", "tcp"), procNetTCPSample)
	writeProcFile(t, filepath.Join(proc, "net", "udp"), "header\n")
	return proc
}

func findPort(t *testing.T, res proto.ListeningPortsResult, protocol string, port int) proto.ListeningPort {
	t.Helper()
	for _, p := range res.Ports {
		if p.Protocol == protocol && p.Port == port {
			return p
		}
	}
	t.Fatalf("no %s port %d in %+v", protocol, port, res.Ports)
	return proto.ListeningPort{}
}

func TestCollectLinuxListeningMapsOwnersAndLowestPidWins(t *testing.T) {
	proc := fakeProc(t)
	symlinkFD(t, proc, 200, "4", "socket:[111]")
	symlinkFD(t, proc, 200, "5", "pipe:[9]")
	writeProcFile(t, filepath.Join(proc, "200", "comm"), "worker\n")
	symlinkFD(t, proc, 100, "3", "socket:[111]")
	writeProcFile(t, filepath.Join(proc, "100", "comm"), "nginx\n")

	res, rpcErr := collectLinuxListening(proc, time.Minute)
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	if res.ProcessInfoIncomplete {
		t.Fatal("process_info_incomplete set although every fd directory was readable")
	}
	web := findPort(t, res, "tcp", 80)
	if web.PID == nil || *web.PID != 100 || web.Process != "nginx" {
		t.Fatalf("port 80 = %+v, want pid 100 nginx", web)
	}
	if other := findPort(t, res, "tcp", 8080); other.PID != nil || other.Process != "" {
		t.Fatalf("port 8080 has an owner: %+v", other)
	}
}

func TestCollectLinuxListeningUnreadableFDDirectoryIsIncomplete(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every fd directory")
	}
	proc := fakeProc(t)
	symlinkFD(t, proc, 300, "3", "socket:[111]")
	if err := os.Chmod(filepath.Join(proc, "300", "fd"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(proc, "300", "fd"), 0o755) })

	res, rpcErr := collectLinuxListening(proc, time.Minute)
	if rpcErr != nil || !res.ProcessInfoIncomplete {
		t.Fatalf("incomplete=%v rpcErr=%+v", res.ProcessInfoIncomplete, rpcErr)
	}
}

func TestCollectLinuxListeningExpiredScanIsIncomplete(t *testing.T) {
	proc := fakeProc(t)
	symlinkFD(t, proc, 100, "3", "socket:[111]")
	res, rpcErr := collectLinuxListening(proc, -time.Second)
	if rpcErr != nil || !res.ProcessInfoIncomplete {
		t.Fatalf("incomplete=%v rpcErr=%+v", res.ProcessInfoIncomplete, rpcErr)
	}
	if p := findPort(t, res, "tcp", 80); p.PID != nil {
		t.Fatalf("owner resolved after the deadline: %+v", p)
	}
}

func TestCollectLinuxListeningMissingTCPTableIsInternalError(t *testing.T) {
	_, rpcErr := collectLinuxListening(t.TempDir(), time.Minute)
	if rpcErr == nil || rpcErr.Code != proto.ErrInternal {
		t.Fatalf("rpcErr = %+v", rpcErr)
	}
}

func TestListeningPortsSeesOwnSockets(t *testing.T) {
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()

	res, rpcErr := platformListeningPorts()
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	for _, c := range []struct {
		protocol string
		port     int
	}{{"tcp", tcp.Addr().(*net.TCPAddr).Port}, {"udp", udp.LocalAddr().(*net.UDPAddr).Port}} {
		p := findPort(t, res, c.protocol, c.port)
		if p.LocalAddress != "127.0.0.1" || p.PID == nil || *p.PID != os.Getpid() || p.Process == "" {
			t.Errorf("%s port %d = %+v, want 127.0.0.1 owned by pid %d", c.protocol, c.port, p, os.Getpid())
		}
	}
}
