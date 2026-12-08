package e2e

import (
	"os"
	"os/exec"
	"testing"

	"command-relay-mcp/internal/proto"
)

// TestE2E_HostOverview drives host_overview end to end over MCP against a
// real Agent and the real /proc of the test host.
func TestE2E_HostOverview(t *testing.T) {
	h := newHarness(t)

	var out proto.HostOverviewResult
	h.callTool(t, "host_overview", map[string]any{"device_id": "e2e-device"}, &out)

	wantHostname, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	if out.OS != "linux" || out.Arch == "" || out.Hostname != wantHostname {
		t.Errorf("os/arch/hostname = %q/%q/%q, want linux, a non-empty arch and %q", out.OS, out.Arch, out.Hostname, wantHostname)
	}
	if out.UptimeSeconds == nil || *out.UptimeSeconds == 0 {
		t.Errorf("uptime_seconds = %v, want a positive value", out.UptimeSeconds)
	}
	if out.LoadAverage == nil {
		t.Error("load_average is missing")
	}
	if out.Memory == nil || out.Memory.TotalBytes == 0 || out.Memory.AvailableBytes > out.Memory.TotalBytes {
		t.Errorf("memory = %+v, want a non-zero total and available <= total", out.Memory)
	}
	if len(out.Disks) == 0 {
		t.Fatal("disks is empty, want at least one")
	}
	for _, d := range out.Disks {
		if d.Path == "" || d.FSType == "" || d.TotalBytes == 0 || d.FreeBytes > d.TotalBytes {
			t.Errorf("implausible disk %+v", d)
		}
	}

	_, dockerErr := exec.LookPath("docker")
	_, tmuxErr := exec.LookPath("tmux")
	if out.Docker == nil || *out.Docker != (dockerErr == nil) {
		t.Errorf("docker = %v, want %v", out.Docker, dockerErr == nil)
	}
	if out.Tmux == nil || *out.Tmux != (tmuxErr == nil) {
		t.Errorf("tmux = %v, want %v", out.Tmux, tmuxErr == nil)
	}
}
