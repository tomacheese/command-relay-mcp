package e2e

import (
	"strings"
	"testing"
	"time"

	"command-relay-mcp/agent"
)

func TestE2E_CommandExecAsyncPollsToCompletion(t *testing.T) {
	h := newHarness(t)

	begin := time.Now()
	var start agent.CommandExecResult
	h.callTool(t, "command_exec", map[string]any{
		"device_id":       "e2e-device",
		"command":         "echo first; " + cmdSleepThenEcho(2000, "second"),
		"async":           true,
		"kill_on_timeout": false,
	}, &start)
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("async command_exec took %v, want it to return well before the 2s sleep ends", elapsed)
	}
	if !start.Async || start.ProcessID == "" || start.ExecutionID == "" || start.OSPID == 0 ||
		start.ExitCode != nil || start.TimedOut || start.Stdout != "" || start.Stderr != "" {
		t.Fatalf("start = %+v", start)
	}
	if start.OutputRetentionSeconds != 3600 || start.HistoryRetentionSeconds != 24*3600 {
		t.Fatalf("retention seconds = %d, %d, want 3600, %d", start.OutputRetentionSeconds, start.HistoryRetentionSeconds, 24*3600)
	}

	var (
		stdout, stderr strings.Builder
		outOff, errOff int64
		sawRunning     bool
		last           agent.ExecutionGetResult
		deadline       = time.Now().Add(15 * time.Second)
		droppedTotal   int64
	)
	for {
		h.callTool(t, "execution_get", map[string]any{
			"device_id": "e2e-device", "execution_id": start.ExecutionID, "include_output": true,
			"stdout_offset": outOff, "stderr_offset": errOff, "max_bytes": 4,
		}, &last)
		p := last.Process
		if p == nil {
			t.Fatal("execution_get with include_output returned no process block")
		}
		if p.State == "running" {
			sawRunning = true
			if p.ExitCode != nil {
				t.Fatalf("running process = %+v", p)
			}
		}
		if p.NextStdoutOffset != outOff+int64(len(p.Stdout)) || p.NextStderrOffset != errOff+int64(len(p.Stderr)) {
			t.Fatalf("next offsets %d/%d do not follow from %d/%d plus %q/%q",
				p.NextStdoutOffset, p.NextStderrOffset, outOff, errOff, p.Stdout, p.Stderr)
		}
		droppedTotal += p.StdoutDroppedBytes + p.StderrDroppedBytes
		stdout.WriteString(p.Stdout)
		stderr.WriteString(p.Stderr)
		outOff, errOff = p.NextStdoutOffset, p.NextStderrOffset
		if p.State == "exited" && !p.HasMoreOutput {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("polling did not complete in time, last = %+v", p)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if !sawRunning {
		t.Fatal("never observed state=running before the process exited")
	}
	if got := normalizeEOL(stdout.String()); got != "first\nsecond\n" {
		t.Fatalf("stdout = %q, want %q", got, "first\nsecond\n")
	}
	if stderr.Len() != 0 || droppedTotal != 0 {
		t.Fatalf("stderr = %q, dropped = %d, want empty and 0", stderr.String(), droppedTotal)
	}
	p := last.Process
	if p.ExitCode == nil || *p.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", p.ExitCode)
	}
	if p.OutputRetentionSeconds != 3600 || p.HistoryRetentionSeconds != 24*3600 {
		t.Fatalf("retention seconds = %d, %d", p.OutputRetentionSeconds, p.HistoryRetentionSeconds)
	}

	// The history row's end is recorded by a goroutine racing this poll.
	for last.Execution.EndedAt == nil {
		if time.Now().After(deadline) {
			t.Fatal("history row never got ended_at")
		}
		time.Sleep(50 * time.Millisecond)
		h.callTool(t, "execution_get", map[string]any{"device_id": "e2e-device", "execution_id": start.ExecutionID}, &last)
	}
	if last.Execution.ExitCode == nil || *last.Execution.ExitCode != 0 {
		t.Fatalf("history exit code = %v, want 0", last.Execution.ExitCode)
	}
}
