package e2e

import (
	"os"
	"strconv"
	"testing"

	"golang.org/x/sys/windows"

	"command-relay-mcp/agent"
)

const exeSuffix = ".exe"

var testShell = []string{"powershell"}

func cmdSleep(seconds int) string { return "Start-Sleep -Seconds " + strconv.Itoa(seconds) }

func cmdSleepThenEcho(milliseconds int, message string) string {
	return "Start-Sleep -Milliseconds " + strconv.Itoa(milliseconds) + "; echo " + message
}

func cmdThreeLines() string {
	return "1..3 | ForEach-Object { 'line-' + $_; Start-Sleep -Milliseconds 50 }"
}

// processAlive reports whether pid is a process that has not exited yet.
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

// newSandboxManager returns nil: command_read is unsupported on Windows.
func newSandboxManager(t *testing.T) *agent.Manager { return nil }

func requireSandbox(t *testing.T) {
	t.Helper()
	t.Skip("command_read sandbox is unsupported on Windows")
}

func gracefulStopAgent(p *os.Process) error { return p.Kill() }

func skipGracefulShutdown(t *testing.T) {
	t.Helper()
	t.Skip("graceful shutdown is delivered by the service Stop control on Windows; covered by the service smoke test")
}
