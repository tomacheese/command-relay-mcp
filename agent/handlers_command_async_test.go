//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"command-relay-mcp/internal/backend"
	"command-relay-mcp/internal/proto"
)

func newAsyncTestHandlers(t *testing.T) (*CommandHandlers, *HistoryStore) {
	t.Helper()
	mgr := NewManager(backend.NewLinuxBackend([]string{"/bin/bash", "-lc"}), 4<<20, 4<<20, time.Hour)
	hist, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { hist.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hist.StartGC(ctx, 48*time.Hour, time.Hour, nil)
	return NewCommandHandlers(mgr, nil, hist, "pine", 5000), hist
}

func TestCommandExec_AsyncReturnsBeforeProcessExits(t *testing.T) {
	h, hist := newAsyncTestHandlers(t)
	params, _ := json.Marshal(CommandExecParams{KillOnTimeout: boolPtr(false), Command: "echo started; sleep 2; echo done", Async: true})

	begin := time.Now()
	result, rpcErr := h.Exec(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	if elapsed := time.Since(begin); elapsed > time.Second {
		t.Fatalf("async Exec took %v, want it to return well before the 2s sleep ends", elapsed)
	}
	res := result.(CommandExecResult)
	if res.ProcessID == "" || res.ExecutionID == "" || res.OSPID == 0 {
		t.Fatalf("res = %+v", res)
	}
	if !res.Async || res.ExitCode != nil || res.TimedOut || res.Stdout != "" || res.Stderr != "" {
		t.Fatalf("res = %+v", res)
	}
	if res.OutputRetentionSeconds != 3600 || res.HistoryRetentionSeconds != 48*3600 {
		t.Fatalf("retention seconds = %d, %d, want 3600, %d", res.OutputRetentionSeconds, res.HistoryRetentionSeconds, 48*3600)
	}
	if res.HistoryError != "" {
		t.Fatalf("history_error = %q on a successful history write, want empty", res.HistoryError)
	}

	exec, err := hist.Get(res.ExecutionID)
	if err != nil {
		t.Fatalf("hist.Get: %v", err)
	}
	if exec.EndedAt != nil {
		t.Fatalf("EndedAt = %v right after start, want nil", exec.EndedAt)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		exec, err = hist.Get(res.ExecutionID)
		if err != nil {
			t.Fatalf("hist.Get: %v", err)
		}
		if exec.EndedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("history row never got ended_at after the process exited")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if exec.ExitCode == nil || *exec.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", exec.ExitCode)
	}
}

func TestCommandExec_AsyncReportsHistoryWriteFailureInsteadOfAnUnresolvableExecutionID(t *testing.T) {
	h, hist := newAsyncTestHandlers(t)
	hist.Close() // every history write now fails
	params, _ := json.Marshal(CommandExecParams{KillOnTimeout: boolPtr(false), Command: "echo still-runs", Async: true})

	result, rpcErr := h.Exec(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	const wantError = "history write failed; execution_id is not available, use process_read with process_id"
	if res.ExecutionID != "" || res.HistoryError != wantError {
		t.Fatalf("execution_id=%q history_error=%q, want empty and %q", res.ExecutionID, res.HistoryError, wantError)
	}
	if !res.Async || res.ProcessID == "" || res.OSPID == 0 {
		t.Fatalf("res = %+v, want a started async process", res)
	}

	ph := NewProcessHandlers(h.mgr, nil, hist, "pine")
	raw, _ := json.Marshal(ProcessWaitParams{ProcessID: res.ProcessID, TimeoutMs: 5000})
	if _, rpcErr := ph.Wait(context.Background(), raw); rpcErr != nil {
		t.Fatalf("Wait: %+v", rpcErr)
	}
	raw, _ = json.Marshal(ProcessReadParams{ProcessID: res.ProcessID})
	readRes, rpcErr := ph.Read(context.Background(), raw)
	if rpcErr != nil {
		t.Fatalf("Read: %+v", rpcErr)
	}
	if got := readRes.(ProcessReadResult).Stdout; got != "still-runs\n" {
		t.Fatalf("process_read stdout = %q, want %q", got, "still-runs\n")
	}
}

func TestCommandExec_SyncResultCarriesExecutionID(t *testing.T) {
	h, hist := newAsyncTestHandlers(t)
	params, _ := json.Marshal(CommandExecParams{KillOnTimeout: boolPtr(false), Command: "echo hi", TimeoutMs: 2000})

	result, rpcErr := h.Exec(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	if res.Async || res.OutputRetentionSeconds != 0 || res.HistoryRetentionSeconds != 0 {
		t.Fatalf("sync result must not carry async fields: %+v", res)
	}
	if _, err := hist.Get(res.ExecutionID); err != nil {
		t.Fatalf("execution_id %q is not a history row: %v", res.ExecutionID, err)
	}
}

func TestCommandRead_RejectsAsyncBeforeSandboxCheck(t *testing.T) {
	h := newTestCommandHandlers(t) // sandboxMgr is nil
	params, _ := json.Marshal(CommandExecParams{Command: "echo hi", Async: true})

	_, rpcErr := h.Read(context.Background(), params)
	if rpcErr == nil {
		t.Fatal("expected an error")
	}
	if rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "async is not supported by command.read" {
		t.Fatalf("rpcErr = %+v", rpcErr)
	}
}
