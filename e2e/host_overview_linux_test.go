package e2e

import (
	"os/exec"
	"testing"

	"command-relay-mcp/agent"
)

// TestE2E_HostOverview drives host_overview end to end over MCP against a
// real Agent and the real /proc of the test host.
func TestE2E_HostOverview(t *testing.T) {
	h := newHarness(t)

	var out agent.HostOverviewResult
	h.callTool(t, "host_overview", map[string]any{"device_id": "e2e-device"}, &out)

	if out.OS != "linux" || out.Arch == "" || out.Hostname == "" {
		t.Errorf("os/arch/hostname = %q/%q/%q, want linux, a non-empty arch and a non-empty hostname", out.OS, out.Arch, out.Hostname)
	}
	if out.UptimeSeconds == nil || *out.UptimeSeconds <= 0 {
		t.Errorf("uptime_seconds = %v, want a positive value", out.UptimeSeconds)
	}
	if out.LoadAverage == nil {
		t.Error("load_average is missing")
	}
	if out.Memory == nil || out.Memory.TotalBytes == 0 || out.Memory.AvailableBytes == nil {
		t.Errorf("memory = %+v, want total_bytes and available_bytes", out.Memory)
	}
	if len(out.Filesystems) == 0 {
		t.Fatal("filesystems is empty, want at least one")
	}
	for _, fs := range out.Filesystems {
		if fs.MountPoint == "" || fs.FSType == "" || fs.TotalBytes == 0 || fs.FreeBytes > fs.TotalBytes {
			t.Errorf("implausible filesystem %+v", fs)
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
