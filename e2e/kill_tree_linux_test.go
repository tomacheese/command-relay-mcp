package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/agent"
)

// busyChildCmd starts a busy-loop descendant, records its PID in pidFile and
// keeps the shell alive, which is the leak a timeout must not leave behind.
func busyChildCmd(pidFile string) string {
	return "(while :; do :; done) & echo $! > " + pidFile + "; wait"
}

func readChildPID(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid file %s was never written", pidFile)
	return 0
}

// running reports a live, non-zombie process: a killed descendant can stay a
// zombie until its new parent reaps it.
func running(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(data)
	rest := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(rest) > 0 && rest[0] != "Z"
}

func waitNotRunning(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !running(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d is still running", pid)
}

func killChild(t *testing.T, pid int) {
	t.Cleanup(func() {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
}

func TestE2E_KillOnTimeoutFalseLeavesBusyDescendantRunning(t *testing.T) {
	h := newHarness(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	var res agent.CommandExecResult
	h.callTool(t, "command_exec", map[string]any{
		"device_id": "e2e-device", "command": busyChildCmd(pidFile),
		"timeout_ms": 3000, "kill_on_timeout": false,
	}, &res)
	child := readChildPID(t, pidFile)
	killChild(t, child)
	t.Cleanup(func() {
		h.callTool(t, "process_terminate", map[string]any{"device_id": "e2e-device", "process_id": res.ProcessID, "grace_ms": 100}, &agent.ProcessTerminateResult{})
	})

	if !res.TimedOut || res.TreeTerminated {
		t.Fatalf("res = %+v, want a plain timeout", res)
	}
	if !running(child) {
		t.Fatalf("busy descendant %d was killed although kill_on_timeout is false", child)
	}
}

func TestE2E_KillOnTimeoutTrueEndsBusyDescendant(t *testing.T) {
	h := newHarness(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	var res agent.CommandExecResult
	h.callTool(t, "command_exec", map[string]any{
		"device_id": "e2e-device", "command": busyChildCmd(pidFile),
		"timeout_ms": 3000, "kill_on_timeout": true,
	}, &res)
	child := readChildPID(t, pidFile)
	killChild(t, child)

	if !res.TimedOut || !res.TreeTerminated || res.TerminatedProcesses == nil || *res.TerminatedProcesses < 2 {
		t.Fatalf("res = %+v, want a timeout with the shell and its descendant terminated", res)
	}
	waitNotRunning(t, child)

	var got agent.ExecutionGetResult
	h.callTool(t, "execution_get", map[string]any{"device_id": "e2e-device", "execution_id": res.ExecutionID}, &got)
	if !got.Execution.TreeTerminated || got.Execution.TerminatedProcesses == nil || *got.Execution.TerminatedProcesses != *res.TerminatedProcesses {
		t.Fatalf("execution = %+v, want the termination recorded in history", got.Execution)
	}
}

func TestE2E_CommandExecWithoutKillOnTimeoutIsRejectedAndStartsNothing(t *testing.T) {
	h := newHarness(t)
	marker := filepath.Join(t.TempDir(), "ran")

	msg := h.callToolExpectError(t, "command_exec", map[string]any{
		"device_id": "e2e-device", "command": cmdWriteFile(marker),
	})
	if !strings.Contains(msg, "kill_on_timeout") {
		t.Fatalf("error %q does not name kill_on_timeout", msg)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the rejected call ran its command")
	}
}

func TestE2E_ProcessTerminateEndsBusyDescendantOfAsyncExecution(t *testing.T) {
	h := newHarness(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	var start agent.CommandExecResult
	h.callTool(t, "command_exec", map[string]any{
		"device_id": "e2e-device", "command": busyChildCmd(pidFile),
		"async": true, "kill_on_timeout": false,
	}, &start)
	child := readChildPID(t, pidFile)
	killChild(t, child)

	var term agent.ProcessTerminateResult
	h.callTool(t, "process_terminate", map[string]any{"device_id": "e2e-device", "process_id": start.ProcessID, "grace_ms": 500}, &term)
	if !term.Terminated || !term.TreeTerminated || term.TerminatedProcesses == nil || *term.TerminatedProcesses < 2 {
		t.Fatalf("term = %+v", term)
	}
	waitNotRunning(t, child)

	var got agent.ExecutionGetResult
	h.callTool(t, "execution_get", map[string]any{"device_id": "e2e-device", "execution_id": start.ExecutionID}, &got)
	if !got.Execution.TreeTerminated {
		t.Fatalf("execution = %+v, want tree_terminated recorded", got.Execution)
	}
}
