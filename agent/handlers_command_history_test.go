//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

type syncCall func(*CommandHandlers, json.RawMessage) (any, *proto.RPCError)

var syncCalls = map[string]syncCall{
	"exec": func(h *CommandHandlers, p json.RawMessage) (any, *proto.RPCError) {
		return h.Exec(context.Background(), withKillOnTimeoutFalse(p))
	},
	"read": func(h *CommandHandlers, p json.RawMessage) (any, *proto.RPCError) {
		return h.Read(context.Background(), p)
	},
}

// withKillOnTimeoutFalse adds the argument command.exec requires and
// command.read rejects, so one params value can drive both modes.
func withKillOnTimeoutFalse(p json.RawMessage) json.RawMessage {
	var m map[string]any
	if err := json.Unmarshal(p, &m); err != nil {
		panic(err)
	}
	m["kill_on_timeout"] = false
	out, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return out
}

// newTestSyncHandlers returns handlers whose command.read uses the plain
// test backend: these tests cover history recording, not the sandbox.
func newTestSyncHandlers(t *testing.T) (*CommandHandlers, json.RawMessage) {
	h := newTestCommandHandlers(t)
	h.sandboxMgr = h.mgr
	params, _ := json.Marshal(CommandExecParams{Command: "echo hi", TimeoutMs: 2000})
	return h, params
}

func TestSyncCommand_FailedRecordStartReportsHistoryErrorWithoutExecutionID(t *testing.T) {
	for name, call := range syncCalls {
		t.Run(name, func(t *testing.T) {
			h, params := newTestSyncHandlers(t)
			h.hist.Close()

			result, rpcErr := call(h, params)
			if rpcErr != nil {
				t.Fatalf("rpcErr: %+v", rpcErr)
			}
			res := result.(CommandExecResult)
			if res.ExecutionID != "" || res.HistoryError != asyncHistoryErrorMessage {
				t.Fatalf("execution_id=%q history_error=%q, want empty and %q", res.ExecutionID, res.HistoryError, asyncHistoryErrorMessage)
			}
			if res.Stdout != "hi\n" || res.ExitCode == nil || *res.ExitCode != 0 || res.ProcessID == "" {
				t.Fatalf("command result was not preserved: %+v", res)
			}
		})
	}
}

func TestSyncCommand_FailedRecordEndKeepsExecutionIDAndReportsHistoryError(t *testing.T) {
	for name, call := range syncCalls {
		t.Run(name, func(t *testing.T) {
			h, params := newTestSyncHandlers(t)
			if _, err := h.hist.db.Exec(`CREATE TRIGGER fail_end BEFORE UPDATE ON executions BEGIN SELECT RAISE(ABORT, 'forced'); END`); err != nil {
				t.Fatalf("create trigger: %v", err)
			}

			result, rpcErr := call(h, params)
			if rpcErr != nil {
				t.Fatalf("rpcErr: %+v", rpcErr)
			}
			res := result.(CommandExecResult)
			if res.ExecutionID == "" || res.HistoryError != syncHistoryEndErrorMessage {
				t.Fatalf("execution_id=%q history_error=%q, want non-empty and %q", res.ExecutionID, res.HistoryError, syncHistoryEndErrorMessage)
			}
			if _, err := h.hist.Get(res.ExecutionID); err != nil {
				t.Fatalf("execution_id %q does not resolve: %v", res.ExecutionID, err)
			}
		})
	}
}

func TestSyncCommand_SuccessfulHistoryLeavesHistoryErrorEmpty(t *testing.T) {
	for name, call := range syncCalls {
		t.Run(name, func(t *testing.T) {
			h, params := newTestSyncHandlers(t)

			result, rpcErr := call(h, params)
			if rpcErr != nil {
				t.Fatalf("rpcErr: %+v", rpcErr)
			}
			res := result.(CommandExecResult)
			if res.ExecutionID == "" || res.HistoryError != "" {
				t.Fatalf("execution_id=%q history_error=%q, want non-empty and empty", res.ExecutionID, res.HistoryError)
			}
		})
	}
}

func TestSyncCommand_RecordStartBoundedByTimeoutBudget(t *testing.T) {
	const timeoutMs = 300
	for name, call := range syncCalls {
		t.Run(name, func(t *testing.T) {
			h, _ := newTestSyncHandlers(t)
			path := filepath.Join(t.TempDir(), "history.db")
			hist, err := OpenHistoryStore(path)
			if err != nil {
				t.Fatalf("OpenHistoryStore: %v", err)
			}
			t.Cleanup(func() { hist.Close() })
			h.hist = hist
			holdWriteLock(t, path)
			params, _ := json.Marshal(CommandExecParams{Command: "sleep 30", TimeoutMs: timeoutMs})

			begin := time.Now()
			result, rpcErr := call(h, params)
			elapsed := time.Since(begin)
			if rpcErr != nil {
				t.Fatalf("rpcErr: %+v", rpcErr)
			}
			res := result.(CommandExecResult)
			t.Cleanup(func() { _, _ = h.mgr.Terminate(res.ProcessID, 100) })

			if elapsed > timeoutMs*time.Millisecond+time.Second {
				t.Fatalf("call took %v, want within timeout_ms + 1s", elapsed)
			}
			if res.ExecutionID != "" || res.HistoryError != asyncHistoryErrorMessage || !res.TimedOut {
				t.Fatalf("execution_id=%q history_error=%q timed_out=%v, want empty, %q, true", res.ExecutionID, res.HistoryError, res.TimedOut, asyncHistoryErrorMessage)
			}
		})
	}
}
