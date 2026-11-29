package agent

import "command-relay-mcp/internal/backend"

// probeCommander is implemented by a backend whose shell needs a different
// probe than the platform default.
type probeCommander interface{ ProbeCommand() string }

// ProbeSandbox runs a trivial command through b (expected to be a sandboxed
// backend) once and reports whether the sandbox works end to end: it started,
// reported no setup failure, and the command exited 0. A non-zero exit counts
// as unavailable because on Windows a shell that cannot start inside the
// container surfaces only as an exit code. Call this once at Agent startup
// and cache the result — command.read must not re-probe per call.
func ProbeSandbox(b backend.ProcessBackend) bool {
	command := probeCommand
	if p, ok := b.(probeCommander); ok {
		command = p.ProbeCommand()
	}
	h, err := b.Start(backend.StartOptions{Command: command})
	if err != nil {
		return false
	}
	res := h.Wait()
	h.CloseIO()
	return res.Err == nil && !res.SandboxSetupFailed && res.ExitCode == 0
}
