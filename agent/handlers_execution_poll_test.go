//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/backend"
)

type pollFixture struct {
	mgr  *Manager
	hist *HistoryStore
	h    *ExecutionHandlers
}

func newPollFixture(t *testing.T, bufBytes int) *pollFixture {
	t.Helper()
	mgr := NewManager(backend.NewLinuxBackend([]string{"/bin/bash", "-lc"}), bufBytes, bufBytes, time.Hour)
	hist, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { hist.Close() })
	return &pollFixture{mgr: mgr, hist: hist, h: NewExecutionHandlers(mgr, nil, hist)}
}

// start runs command under the fixture's manager and records a history row
// linked to it, returning the execution ID.
func (f *pollFixture) start(t *testing.T, command string) (execID string, rec *ProcessRecord) {
	t.Helper()
	rec, err := f.mgr.Start(backend.StartOptions{Command: command})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	execID = newExecutionID()
	if err := f.hist.RecordStart(context.Background(), ExecutionStart{
		ExecutionID: execID, ProcessID: rec.ID, DeviceID: "pine", Mode: "write",
		Command: command, StartedAt: rec.StartedAt,
	}); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	return execID, rec
}

func (f *pollFixture) get(t *testing.T, p ExecutionGetParams) ExecutionGetResult {
	t.Helper()
	res, rpcErr := f.h.Get(context.Background(), mustMarshal(t, p))
	if rpcErr != nil {
		t.Fatalf("Get: %+v", rpcErr)
	}
	return res.(ExecutionGetResult)
}

func waitExited(t *testing.T, rec *ProcessRecord) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, timedOut := rec.Wait(ctx); timedOut {
		t.Fatal("process did not exit in time")
	}
}

func TestExecutionGet_PollingWithOffsetsReconstructsOutputExactly(t *testing.T) {
	f := newPollFixture(t, 4<<20)
	execID, rec := f.start(t, "printf 'abcdefghij'; printf 'ERR0123' >&2; sleep 0.3")

	first := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, MaxBytes: 3})
	if first.Process == nil || first.Process.State != processStateRunning {
		t.Fatalf("first poll = %+v, want a running process block", first.Process)
	}
	if first.Process.ExitCode != nil {
		t.Fatalf("exit code while running = %v, want nil", first.Process.ExitCode)
	}

	waitExited(t, rec)

	var stdout, stderr strings.Builder
	var outOff, errOff int64
	var last *ExecutionProcess
	for i := 0; i < 20; i++ {
		res := f.get(t, ExecutionGetParams{
			ExecutionID: execID, IncludeOutput: true,
			StdoutOffset: outOff, StderrOffset: errOff, MaxBytes: 3,
		})
		last = res.Process
		if len(last.Stdout) > 3 || len(last.Stderr) > 3 {
			t.Fatalf("chunk exceeds max_bytes: %q / %q", last.Stdout, last.Stderr)
		}
		if last.NextStdoutOffset != outOff+int64(len(last.Stdout)) || last.NextStderrOffset != errOff+int64(len(last.Stderr)) {
			t.Fatalf("next offsets %d/%d do not follow from %d/%d plus %q/%q",
				last.NextStdoutOffset, last.NextStderrOffset, outOff, errOff, last.Stdout, last.Stderr)
		}
		stdout.WriteString(last.Stdout)
		stderr.WriteString(last.Stderr)
		outOff, errOff = last.NextStdoutOffset, last.NextStderrOffset
		if last.State == processStateExited && !last.HasMoreOutput {
			break
		}
	}
	if last.State != processStateExited || last.HasMoreOutput {
		t.Fatalf("polling did not reach completion: %+v", last)
	}
	if stdout.String() != "abcdefghij" || stderr.String() != "ERR0123" {
		t.Fatalf("reconstructed stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if last.ExitCode == nil || *last.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", last.ExitCode)
	}
	if last.StdoutDroppedBytes != 0 || last.StderrDroppedBytes != 0 {
		t.Fatalf("dropped = %d/%d, want 0/0", last.StdoutDroppedBytes, last.StderrDroppedBytes)
	}
}

func TestExecutionGet_HasMoreOutputWhileChunkLimited(t *testing.T) {
	f := newPollFixture(t, 4<<20)
	execID, rec := f.start(t, "printf 'abcdef'")
	waitExited(t, rec)

	res := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, MaxBytes: 4})
	if res.Process.Stdout != "abcd" || !res.Process.HasMoreOutput {
		t.Fatalf("first chunk = %+v, want abcd with more output", res.Process)
	}
	res = f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: 4, MaxBytes: 4})
	if res.Process.Stdout != "ef" || res.Process.HasMoreOutput || res.Process.NextStdoutOffset != 6 {
		t.Fatalf("final chunk = %+v, want ef, no more output, next 6", res.Process)
	}
}

func TestExecutionGet_ReportsDroppedBytesWhenBufferWrapped(t *testing.T) {
	const bufBytes = 1 << 10
	f := newPollFixture(t, bufBytes)
	execID, rec := f.start(t, "head -c 3072 /dev/zero | tr '\\0' 'a'")
	waitExited(t, rec)

	res := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	p := res.Process
	if p.StdoutDroppedBytes != 3072-bufBytes {
		t.Fatalf("StdoutDroppedBytes = %d, want %d", p.StdoutDroppedBytes, 3072-bufBytes)
	}
	if len(p.Stdout) != bufBytes || p.NextStdoutOffset != 3072 || p.HasMoreOutput {
		t.Fatalf("len(Stdout)=%d next=%d more=%v, want %d/3072/false", len(p.Stdout), p.NextStdoutOffset, p.HasMoreOutput, bufBytes)
	}
	if p.StderrDroppedBytes != 0 {
		t.Fatalf("StderrDroppedBytes = %d, want 0", p.StderrDroppedBytes)
	}

	// A caller already past the dropped region loses nothing.
	res = f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: 2500})
	if res.Process.StdoutDroppedBytes != 0 || len(res.Process.Stdout) != 3072-2500 {
		t.Fatalf("resumed poll dropped=%d len=%d, want 0/%d", res.Process.StdoutDroppedBytes, len(res.Process.Stdout), 3072-2500)
	}
}

func TestExecutionGet_UnavailableWhenRuntimeRecordIsGone(t *testing.T) {
	f := newPollFixture(t, 1024)
	for name, processID := range map[string]string{"unknown process": "no-such-process", "empty process id": ""} {
		if err := f.hist.RecordStart(context.Background(), ExecutionStart{
			ExecutionID: "exec-" + name, ProcessID: processID, DeviceID: "pine", Mode: "write",
			Command: "true", StartedAt: time.Now(),
		}); err != nil {
			t.Fatalf("RecordStart: %v", err)
		}
		res := f.get(t, ExecutionGetParams{ExecutionID: "exec-" + name, IncludeOutput: true, StdoutOffset: 7, StderrOffset: 9})
		p := res.Process
		if p == nil || p.State != processStateUnavailable {
			t.Fatalf("%s: process = %+v, want unavailable", name, p)
		}
		if p.Stdout != "" || p.Stderr != "" || p.ExitCode != nil || p.HasMoreOutput ||
			p.StdoutDroppedBytes != 0 || p.StderrDroppedBytes != 0 ||
			p.NextStdoutOffset != 7 || p.NextStderrOffset != 9 {
			t.Fatalf("%s: process = %+v, want empty output and unchanged offsets", name, p)
		}
		if p.OutputRetentionSeconds != 3600 {
			t.Fatalf("%s: OutputRetentionSeconds = %d, want 3600", name, p.OutputRetentionSeconds)
		}
	}
}

func TestExecutionGet_RejectsNegativeOffsets(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, _ := f.start(t, "true")

	_, rpcErr := f.h.Get(context.Background(), mustMarshal(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: -1}))
	if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != "stdout_offset must be >= 0, got -1" {
		t.Fatalf("stdout rpcErr = %+v", rpcErr)
	}
	_, rpcErr = f.h.Get(context.Background(), mustMarshal(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StderrOffset: -5}))
	if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != "stderr_offset must be >= 0, got -5" {
		t.Fatalf("stderr rpcErr = %+v", rpcErr)
	}
}

func TestExecutionGet_WithoutIncludeOutputHasNoProcessBlock(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, _ := f.start(t, "echo hi")

	res := f.get(t, ExecutionGetParams{ExecutionID: execID})
	if res.Process != nil {
		t.Fatalf("Process = %+v, want nil", res.Process)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(raw), `"process"`) {
		t.Fatalf("serialized result has a process key: %s", raw)
	}
}

func TestProcessRead_DroppedBytesMatchTruncatedBefore(t *testing.T) {
	const bufBytes = 1 << 10
	mgr := NewManager(backend.NewLinuxBackend([]string{"/bin/bash", "-lc"}), bufBytes, bufBytes, time.Hour)
	hist, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { hist.Close() })
	ph := NewProcessHandlers(mgr, nil, hist, "pine")

	rec, err := mgr.Start(backend.StartOptions{Command: "head -c 3072 /dev/zero | tr '\\0' 'a'"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitExited(t, rec)

	read := func(stdoutOffset int64) ProcessReadResult {
		res, rpcErr := ph.Read(context.Background(), mustMarshal(t, ProcessReadParams{ProcessID: rec.ID, StdoutOffset: stdoutOffset}))
		if rpcErr != nil {
			t.Fatalf("Read: %+v", rpcErr)
		}
		return res.(ProcessReadResult)
	}
	if r := read(0); r.StdoutDroppedBytes != 3072-bufBytes || !r.StdoutTruncatedBefore || r.StderrDroppedBytes != 0 || r.StderrTruncatedBefore {
		t.Fatalf("read from 0 = dropped %d/%d truncated %v/%v", r.StdoutDroppedBytes, r.StderrDroppedBytes, r.StdoutTruncatedBefore, r.StderrTruncatedBefore)
	}
	if r := read(3072 - bufBytes); r.StdoutDroppedBytes != 0 || r.StdoutTruncatedBefore {
		t.Fatalf("read from oldest retained = dropped %d truncated %v, want 0/false", r.StdoutDroppedBytes, r.StdoutTruncatedBefore)
	}
}
