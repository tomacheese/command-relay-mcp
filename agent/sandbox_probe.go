package agent

import (
	"log"
	"sync"
	"time"

	"command-relay-mcp/internal/backend"
)

// sandboxProbeTimeout bounds the startup probe: a shell that never exits
// inside the sandbox must not keep the Agent from connecting.
const sandboxProbeTimeout = 30 * time.Second

// probeCommander is implemented by a backend whose shell needs a different
// probe than the platform default.
type probeCommander interface{ ProbeCommand() string }

// ProbeSandbox runs a trivial command through b (expected to be a sandboxed
// backend) once and reports whether the sandbox works end to end: it started,
// reported no setup failure, and the command exited 0 within
// sandboxProbeTimeout. A non-zero exit counts as unavailable because on
// Windows a shell that cannot start inside the container surfaces only as an
// exit code. Call this once at Agent startup and cache the result —
// command.read must not re-probe per call.
func ProbeSandbox(b backend.ProcessBackend) bool {
	return probeSandbox(b, sandboxProbeTimeout)
}

func probeSandbox(b backend.ProcessBackend, timeout time.Duration) bool {
	command := probeCommand
	if p, ok := b.(probeCommander); ok {
		command = p.ProbeCommand()
	}

	var (
		mu        sync.Mutex
		handle    backend.ProcessHandle
		abandoned bool
	)
	terminate := func(h backend.ProcessHandle) {
		if err := h.Terminate(1000); err != nil {
			log.Printf("agent: terminating the timed-out sandbox probe: %v", err)
		}
	}
	result := make(chan bool, 1)
	go func() {
		h, err := b.Start(backend.StartOptions{Command: command})
		if err != nil {
			result <- false
			return
		}
		mu.Lock()
		handle = h
		late := abandoned
		mu.Unlock()
		if late {
			terminate(h)
		}
		res := h.Wait()
		h.CloseIO()
		result <- res.Err == nil && !res.SandboxSetupFailed && res.ExitCode == 0
	}()

	select {
	case ok := <-result:
		return ok
	case <-time.After(timeout):
		log.Printf("agent: sandbox probe timed out after %s", timeout)
		mu.Lock()
		abandoned = true
		h := handle
		mu.Unlock()
		if h != nil {
			terminate(h)
		}
		return false
	}
}
