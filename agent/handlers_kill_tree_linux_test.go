package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// spawnChildCmd starts a long sleep in the background, records its PID in
// pidFile and then waits for it, so the shell outlives the call's timeout.
func spawnChildCmd(pidFile string) string {
	return "sleep 300 & echo $! > " + pidFile + "; wait"
}

func readPID(t *testing.T, pidFile string) int {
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

// pidRunning reports whether pid exists and is not a zombie; a killed child
// whose parent is gone can stay a zombie until init reaps it.
func pidRunning(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(data)
	rest := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
	return len(rest) > 0 && rest[0] != "Z"
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !pidRunning(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("pid %d is still running", pid)
}

func killPID(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func execParams(t *testing.T, p CommandExecParams) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCommandExec_KillOnTimeoutTrueEndsTheWholeTree(t *testing.T) {
	h := newTestCommandHandlers(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	result, rpcErr := h.Exec(context.Background(), execParams(t, CommandExecParams{
		Command: spawnChildCmd(pidFile), TimeoutMs: 3000, KillOnTimeout: boolPtr(true),
	}))
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	child := readPID(t, pidFile)
	t.Cleanup(func() { killPID(child) })

	if !res.TimedOut || res.ExitCode != nil {
		t.Fatalf("TimedOut=%v ExitCode=%v, want a timeout without an exit code", res.TimedOut, res.ExitCode)
	}
	if !res.TreeTerminated || res.TerminatedProcesses == nil || *res.TerminatedProcesses < 2 {
		t.Fatalf("TreeTerminated=%v TerminatedProcesses=%v, want true and at least 2 (shell and sleep)", res.TreeTerminated, res.TerminatedProcesses)
	}
	waitGone(t, child)
	waitGone(t, res.OSPID)

	row, err := h.hist.Get(res.ExecutionID)
	if err != nil {
		t.Fatalf("hist.Get: %v", err)
	}
	if !row.TreeTerminated || row.TerminatedProcesses == nil || *row.TerminatedProcesses != *res.TerminatedProcesses {
		t.Fatalf("history row = %+v, want the same termination as the result", row)
	}
}

func TestCommandExec_KillOnTimeoutFalseLeavesTheTreeRunning(t *testing.T) {
	h := newTestCommandHandlers(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	result, rpcErr := h.Exec(context.Background(), execParams(t, CommandExecParams{
		Command: spawnChildCmd(pidFile), TimeoutMs: 3000, KillOnTimeout: boolPtr(false),
	}))
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	child := readPID(t, pidFile)
	t.Cleanup(func() { killPID(child) })
	t.Cleanup(func() { _, _ = h.mgr.Terminate(res.ProcessID, 100) })

	if !res.TimedOut || res.TreeTerminated || res.TerminatedProcesses != nil {
		t.Fatalf("result = %+v, want a plain timeout", res)
	}
	if !pidRunning(child) || !pidRunning(res.OSPID) {
		t.Fatalf("shell %d or child %d was killed although kill_on_timeout is false", res.OSPID, child)
	}
}

func TestCommandExec_CancelledContextWithKillOnTimeoutEndsTheTree(t *testing.T) {
	h := newTestCommandHandlers(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel only after the child exists, without failing from a goroutine.
	go func() {
		defer cancel()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if data, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(data)) != "" {
				return
			}
		}
	}()

	result, rpcErr := h.Exec(ctx, execParams(t, CommandExecParams{
		Command: spawnChildCmd(pidFile), TimeoutMs: 60000, KillOnTimeout: boolPtr(true),
	}))
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	child := readPID(t, pidFile)
	t.Cleanup(func() { killPID(child) })

	if !res.TimedOut || !res.TreeTerminated {
		t.Fatalf("result = %+v, want the cancelled wait to end the tree", res)
	}
	waitGone(t, child)
}

func TestCommandExec_KillOnTimeoutTrueDoesNothingWhenTheCommandExitsInTime(t *testing.T) {
	h := newTestCommandHandlers(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	result, rpcErr := h.Exec(context.Background(), execParams(t, CommandExecParams{
		Command: "sleep 300 & echo $! > " + pidFile, TimeoutMs: 5000, KillOnTimeout: boolPtr(true),
	}))
	if rpcErr != nil {
		t.Fatalf("rpcErr: %+v", rpcErr)
	}
	res := result.(CommandExecResult)
	child := readPID(t, pidFile)
	t.Cleanup(func() { killPID(child) })

	if res.TimedOut || res.TreeTerminated || res.TerminatedProcesses != nil {
		t.Fatalf("result = %+v, want a normal completion", res)
	}
	if !pidRunning(child) {
		t.Fatal("a normally completing call must not end a descendant it left running")
	}
}

func TestProcessTerminate_EndsDescendantsAndRecordsIt(t *testing.T) {
	h := newTestProcessHandlers(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")

	startAny, rpcErr := h.Start(context.Background(), mustMarshal(t, ProcessStartParams{
		Command: spawnChildCmd(pidFile), KillOnTimeout: boolPtr(false),
	}))
	if rpcErr != nil {
		t.Fatalf("Start rpcErr: %+v", rpcErr)
	}
	started := startAny.(ProcessStartResult)
	child := readPID(t, pidFile)
	t.Cleanup(func() { killPID(child) })

	termAny, rpcErr := h.Terminate(context.Background(), mustMarshal(t, ProcessTerminateParams{ProcessID: started.ProcessID, GraceMs: 500}))
	if rpcErr != nil {
		t.Fatalf("Terminate rpcErr: %+v", rpcErr)
	}
	term := termAny.(ProcessTerminateResult)
	if !term.Terminated || !term.TreeTerminated || term.TerminatedProcesses == nil || *term.TerminatedProcesses < 2 {
		t.Fatalf("result = %+v, want the shell and its sleep counted", term)
	}
	waitGone(t, child)

	rows, err := h.hist.List(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("hist.List = %v, %v", rows, err)
	}
	if !rows[0].TreeTerminated || rows[0].TerminatedProcesses == nil || *rows[0].TerminatedProcesses != *term.TerminatedProcesses {
		t.Fatalf("history row = %+v", rows[0])
	}
}

func TestKillOnTimeoutIsRequiredAndStartsNothingWhenMissing(t *testing.T) {
	const want = "kill_on_timeout is required: send true to end the process tree on timeout, or false to leave it running"
	cases := []struct {
		name string
		raw  string
	}{
		{"exec absent", `{"command":"true"}`},
		{"exec null", `{"command":"true","kill_on_timeout":null}`},
		{"exec async absent", `{"command":"true","async":true}`},
		{"exec async null", `{"command":"true","async":true,"kill_on_timeout":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestCommandHandlers(t)
			_, rpcErr := h.Exec(context.Background(), json.RawMessage(tc.raw))
			if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != want {
				t.Fatalf("rpcErr = %+v, want invalid_request %q", rpcErr, want)
			}
			if n := len(h.mgr.List()); n != 0 {
				t.Fatalf("%d processes were started", n)
			}
			if rows, _ := h.hist.List(10); len(rows) != 0 {
				t.Fatalf("%d history rows were written", len(rows))
			}
		})
	}
	for _, raw := range []string{`{"command":"true"}`, `{"command":"true","kill_on_timeout":null}`} {
		h := newTestProcessHandlers(t)
		_, rpcErr := h.Start(context.Background(), json.RawMessage(raw))
		if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != want {
			t.Fatalf("Start(%s) rpcErr = %+v, want invalid_request %q", raw, rpcErr, want)
		}
		if n := len(h.mgr.List()); n != 0 {
			t.Fatalf("Start(%s) started %d processes", raw, n)
		}
	}
}

func TestKillOnTimeoutTrueAndFalseAreAcceptedWhereRequired(t *testing.T) {
	for _, v := range []string{"true", "false"} {
		for _, async := range []string{"false", "true"} {
			h := newTestCommandHandlers(t)
			if _, rpcErr := h.Exec(context.Background(), json.RawMessage(`{"command":"true","timeout_ms":2000,"async":`+async+`,"kill_on_timeout":`+v+`}`)); rpcErr != nil {
				t.Fatalf("Exec async=%s kill_on_timeout=%s: %+v", async, v, rpcErr)
			}
		}
		ph := newTestProcessHandlers(t)
		if _, rpcErr := ph.Start(context.Background(), json.RawMessage(`{"command":"true","kill_on_timeout":`+v+`}`)); rpcErr != nil {
			t.Fatalf("Start kill_on_timeout=%s: %+v", v, rpcErr)
		}
	}
}

func TestCommandRead_RejectsKillOnTimeoutButAcceptsNull(t *testing.T) {
	h, _ := newTestSyncHandlers(t)

	for _, v := range []string{"true", "false"} {
		_, rpcErr := h.Read(context.Background(), json.RawMessage(`{"command":"true","kill_on_timeout":`+v+`}`))
		if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != "kill_on_timeout is not supported by command.read" {
			t.Fatalf("kill_on_timeout=%s: rpcErr = %+v", v, rpcErr)
		}
	}
	for _, raw := range []string{`{"command":"true","timeout_ms":2000}`, `{"command":"true","timeout_ms":2000,"kill_on_timeout":null}`} {
		if _, rpcErr := h.Read(context.Background(), json.RawMessage(raw)); rpcErr != nil {
			t.Fatalf("Read(%s) rpcErr = %+v, want success", raw, rpcErr)
		}
	}
}
