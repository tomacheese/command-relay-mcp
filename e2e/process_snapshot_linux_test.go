package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

// TestE2E_ProcessSnapshot drives process_snapshot end to end over MCP against
// a real Agent and the real /proc of the test host, using a process the Agent
// did not start.
func TestE2E_ProcessSnapshot(t *testing.T) {
	h := newHarness(t)

	marker := strconv.Itoa(100000 + os.Getpid())
	child := exec.Command("sleep", marker)
	if err := child.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })

	var out proto.ProcessSnapshotResult
	h.callTool(t, "process_snapshot", map[string]any{"device_id": "e2e-device", "filter": "sleep " + marker}, &out)
	if out.MatchedCount != 1 || len(out.Processes) != 1 || out.Truncated {
		t.Fatalf("marker result = %+v, want exactly the sleep process", out)
	}
	got := out.Processes[0]
	if got.PID != child.Process.Pid || got.PPID != os.Getpid() || got.Name != "sleep" || got.Command != "sleep "+marker {
		t.Errorf("process = %+v, want pid %d ppid %d name sleep command %q", got, child.Process.Pid, os.Getpid(), "sleep "+marker)
	}
	if got.User == "" || got.RSSBytes == nil || *got.RSSBytes == 0 || got.ElapsedSeconds == nil || got.CPUSeconds == nil || got.CPUPercent == nil {
		t.Errorf("process fields missing: %+v", got)
	}

	// The in-process Agent is the test binary and was not started by the Agent either.
	var self proto.ProcessSnapshotResult
	h.callTool(t, "process_snapshot", map[string]any{"device_id": "e2e-device", "filter": filepath.Base(os.Args[0]), "limit": 1000}, &self)
	found := false
	for _, p := range self.Processes {
		found = found || p.PID == os.Getpid()
	}
	if !found {
		t.Errorf("own pid %d not listed: %+v", os.Getpid(), self)
	}

	var limited proto.ProcessSnapshotResult
	h.callTool(t, "process_snapshot", map[string]any{"device_id": "e2e-device", "limit": 1, "sort": "memory"}, &limited)
	if len(limited.Processes) != 1 || !limited.Truncated || limited.MatchedCount <= 1 {
		t.Errorf("limit 1 result = %+v, want one process, truncated and matched_count > 1", limited)
	}

	var none proto.ProcessSnapshotResult
	h.callTool(t, "process_snapshot", map[string]any{"device_id": "e2e-device", "filter": "no-such-process-" + marker}, &none)
	if len(none.Processes) != 0 || none.MatchedCount != 0 || none.Truncated {
		t.Errorf("non-matching filter result = %+v, want empty", none)
	}

	msg := h.callToolExpectError(t, "process_snapshot", map[string]any{"device_id": "e2e-device", "sort": "bogus"})
	if !strings.Contains(msg, "invalid_request") || !strings.Contains(msg, `sort "bogus" is not one of pid, cpu, memory, elapsed`) {
		t.Errorf("bad sort error = %q", msg)
	}
}
