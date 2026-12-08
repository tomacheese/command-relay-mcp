package e2e

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"command-relay-mcp/internal/proto"
)

// TestE2E_NetworkProbes drives the four network tools over MCP against a real
// Agent, using sockets and an HTTP server owned by the test process.
func TestE2E_NetworkProbes(t *testing.T) {
	h := newHarness(t)
	device := map[string]any{"device_id": "e2e-device"}
	with := func(extra map[string]any) map[string]any {
		args := map[string]any{}
		for k, v := range device {
			args[k] = v
		}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port

	var dns proto.DNSLookupResult
	h.callTool(t, "dns_lookup", with(map[string]any{"name": "127.0.0.1"}), &dns)
	if !dns.OK || len(dns.Addresses) != 1 || dns.Addresses[0] != "127.0.0.1" {
		t.Errorf("dns_lookup = %+v", dns)
	}

	var tcp proto.TCPProbeResult
	h.callTool(t, "tcp_probe", with(map[string]any{"host": "127.0.0.1", "port": port}), &tcp)
	if !tcp.OK || tcp.RemoteAddress != listener.Addr().String() {
		t.Errorf("tcp_probe = %+v, want connection to %s", tcp, listener.Addr())
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
	}))
	defer srv.Close()
	var probe proto.HTTPProbeResult
	h.callTool(t, "http_probe", with(map[string]any{"url": srv.URL}), &probe)
	if !probe.OK || probe.StatusCode == nil || *probe.StatusCode != 301 || probe.RedirectTarget != srv.URL+"/elsewhere" {
		t.Errorf("http_probe = %+v", probe)
	}

	var ports proto.ListeningPortsResult
	h.callTool(t, "listening_ports", device, &ports)
	found := false
	for _, p := range ports.Ports {
		if p.Protocol == "tcp" && p.Port == port {
			found = true
			if p.PID == nil || *p.PID != os.Getpid() {
				t.Errorf("listening_ports owner of %d = %+v, want pid %d", port, p, os.Getpid())
			}
		}
	}
	if !found {
		t.Errorf("listening_ports does not list tcp port %d: %+v", port, ports.Ports)
	}
}
