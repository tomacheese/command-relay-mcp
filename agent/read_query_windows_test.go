package agent

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

// grandchildScript starts a long-running ping.exe with its output redirected
// to files, prints its PID, then blocks so the query runs into its deadline.
func grandchildScript(t *testing.T) readQueryCommand {
	t.Helper()
	dir := t.TempDir()
	script := "$p = Start-Process -PassThru -WindowStyle Hidden -FilePath ping.exe -ArgumentList '-n','120','127.0.0.1'" +
		" -RedirectStandardOutput '" + filepath.Join(dir, "out.txt") + "'" +
		" -RedirectStandardError '" + filepath.Join(dir, "err.txt") + "'; $p.Id; Start-Sleep 120"
	return readQueryCommand{name: "powershell.exe", args: []string{"-NoProfile", "-NonInteractive", "-Command", script}}
}

// detachedGrandchildScript starts ping.exe through WMI so it inherits none of
// the shell's pipe handles, then exits. A grandchild holding the capture pipes
// would make Wait fail with exec.ErrWaitDelay even though the command exited.
func detachedGrandchildScript() readQueryCommand {
	script := "(Invoke-CimMethod -ClassName Win32_Process -MethodName Create" +
		" -Arguments @{CommandLine='ping.exe -n 120 127.0.0.1'}).ProcessId"
	return readQueryCommand{name: "powershell.exe", args: []string{"-NoProfile", "-NonInteractive", "-Command", script}}
}

func parseGrandchildPID(t *testing.T, stdout string) uint32 {
	t.Helper()
	pid, err := strconv.ParseUint(strings.TrimSpace(stdout), 10, 32)
	if err != nil {
		t.Fatalf("stdout = %q, want the grandchild PID: %v", stdout, err)
	}
	t.Cleanup(func() { killPID(pid) })
	return uint32(pid)
}

func killPID(pid uint64) {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_ = windows.TerminateProcess(h, 1)
}

func processRunning(pid uint32) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}

func waitProcessGone(pid uint32, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if !processRunning(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return !processRunning(pid)
}

func TestReadQueryProcessTree_Timeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, rpcErr := runReadQueryCommand(ctx, grandchildScript(t))
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	if !result.TimedOut {
		t.Fatalf("TimedOut = false, result = %+v", result)
	}
	pid := parseGrandchildPID(t, result.Stdout)
	if !waitProcessGone(pid, 5*time.Second) {
		t.Fatalf("grandchild %d still running after the timeout", pid)
	}
}

func TestReadQueryProcessTree_Cancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(5*time.Second, cancel)
	result, rpcErr := runReadQueryCommand(ctx, grandchildScript(t))
	if rpcErr == nil || rpcErr.Code != proto.ErrTimeout || rpcErr.Message != "read query was canceled" {
		t.Fatalf("error = %+v, want canceled", rpcErr)
	}
	pid := parseGrandchildPID(t, result.Stdout)
	if !waitProcessGone(pid, 5*time.Second) {
		t.Fatalf("grandchild %d still running after the cancellation", pid)
	}
}

func TestReadQueryProcessTree_NormalExit(t *testing.T) {
	result, rpcErr := runReadQueryCommand(context.Background(), detachedGrandchildScript())
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	if result.TimedOut || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("result = %+v, want exit code 0", result)
	}
	pid := parseGrandchildPID(t, result.Stdout)
	if !processRunning(pid) {
		t.Fatalf("grandchild %d was killed although the command exited normally", pid)
	}
}
