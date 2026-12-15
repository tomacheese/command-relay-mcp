package e2e

import (
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
)

const exeSuffix = ""

var testShell = []string{"/bin/bash", "-lc"}

func cmdSleep(seconds int) string { return "sleep " + strconv.Itoa(seconds) }

func cmdSleepThenEcho(milliseconds int, message string) string {
	return "sleep " + strconv.FormatFloat(float64(milliseconds)/1000, 'f', -1, 64) + "; echo " + message
}

// cmdThreeLines prints line-1, line-2, line-3 with a short pause between them.
func cmdThreeLines() string { return "for i in 1 2 3; do echo line-$i; sleep 0.05; done" }

// cmdWriteFile is a command that writes a file at path.
func cmdWriteFile(path string) string { return "echo x > " + path }

// cmdWriteScratch is a command that writes a file into the sandbox's scratch
// directory, which must succeed.
func cmdWriteScratch() string { return `echo x > "$RC_SANDBOX_SCRATCH_DIR/control.txt"` }

// cmdConnect is a command that opens a TCP connection to addr (host:port).
func cmdConnect(addr string) string { return "echo connect-attempt > /dev/tcp/" + addr }

func processAlive(pid int) bool {
	_, err := os.Stat("/proc/" + strconv.Itoa(pid))
	return err == nil
}

// newSandboxManager returns the command_read manager backed by the real,
// separately built agent binary, or nil when the sandbox is unsupported.
func newSandboxManager(t *testing.T) *agent.Manager {
	t.Helper()
	sandboxBackend := backend.NewSandboxedBackend(realAgentBinary(t), testShell)
	if ok, _ := agent.ProbeSandbox(sandboxBackend); !ok {
		return nil
	}
	return agent.NewManager(sandboxBackend, 4<<20, 4<<20, time.Hour)
}

func requireSandbox(t *testing.T) {
	t.Helper()
}

func gracefulStopAgent(p *os.Process) error { return p.Signal(syscall.SIGTERM) }

func skipGracefulShutdown(t *testing.T) {
	t.Helper()
}
