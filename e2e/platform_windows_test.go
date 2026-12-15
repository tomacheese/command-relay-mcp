package e2e

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
)

const exeSuffix = ".exe"

// testShell is Windows PowerShell unless RC_TEST_SHELL names another shell
// (for example the path of pwsh).
var testShell = []string{shellFromEnv("powershell")}

func shellFromEnv(fallback string) string {
	if shell := os.Getenv("RC_TEST_SHELL"); shell != "" {
		return shell
	}
	return fallback
}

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

// cmdWriteFile is a command that writes a file at path and fails on error.
func cmdWriteFile(path string) string {
	return "Set-Content -LiteralPath '" + path + "' -Value x -ErrorAction Stop"
}

// cmdWriteScratch is a command that writes a file into the sandbox's scratch
// directory, which must succeed.
func cmdWriteScratch() string {
	return "Set-Content -LiteralPath (Join-Path $env:RC_SANDBOX_SCRATCH_DIR 'control.txt') -Value x -ErrorAction Stop"
}

// cmdConnect is a command that opens a TCP connection to addr (host:port)
// and fails when it cannot. It uses a native program because PowerShell runs
// in ConstrainedLanguage inside the sandbox, which rejects TcpClient by
// itself and would make the denial look proven without being so.
func cmdConnect(addr string) string {
	return "curl.exe -sS -m 3 -o NUL http://" + addr + "/; exit $LASTEXITCODE"
}

// newSandboxManager returns the command_read manager backed by the real
// AppContainer backend, or nil when the sandbox probe fails.
func newSandboxManager(t *testing.T) *agent.Manager {
	t.Helper()
	name := fmt.Sprintf("command-relay-e2e-%d", os.Getpid())
	profile, err := backend.EnsureAppContainerProfile(name)
	if err != nil {
		t.Fatalf("EnsureAppContainerProfile: %v", err)
	}
	t.Cleanup(func() {
		if err := backend.DeleteAppContainerProfile(name); err != nil {
			t.Errorf("DeleteAppContainerProfile: %v", err)
		}
	})
	sandboxBackend := backend.NewAppContainerBackend(testShell, profile)
	if ok, _ := agent.ProbeSandbox(sandboxBackend); !ok {
		return nil
	}
	return agent.NewManager(sandboxBackend, 4<<20, 4<<20, time.Hour)
}

func requireSandbox(t *testing.T) {
	t.Helper()
}

func gracefulStopAgent(p *os.Process) error { return p.Kill() }

func skipGracefulShutdown(t *testing.T) {
	t.Helper()
	t.Skip("graceful shutdown is delivered by the service Stop control on Windows, not by a signal")
}
