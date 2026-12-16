//go:build !windows

package agent

import (
	"context"
	"errors"
	"os/exec"
	"time"

	"command-relay-mcp/internal/proto"
)

// CollectProbes measures what a non-Windows Agent reports: whether passwordless
// sudo works for the Agent's own user.
func CollectProbes(ctx context.Context) proto.Probes {
	sudo := collectSudo(ctx, measureTimeout)
	return proto.Probes{Sudo: &sudo}
}

// collectSudo runs `sudo -n true` with a fixed argument vector: it succeeds
// only when sudo needs no password, which is what command_exec would see.
func collectSudo(ctx context.Context, timeout time.Duration) proto.Probe {
	path, err := exec.LookPath("sudo")
	if errors.Is(err, exec.ErrNotFound) {
		return sudoProbeFromRun(errSudoNotFound, -1, "", false, time.Now())
	}
	if err != nil {
		return sudoProbeFromRun(err, -1, "", false, time.Now())
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stderr := &cappedBuffer{}
	cmd := exec.CommandContext(runCtx, path, "-n", "true")
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	runErr := cmd.Run()
	exitCode := -1
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		exitCode = exit.ExitCode()
	}
	timedOut := errors.Is(runCtx.Err(), context.DeadlineExceeded)
	return sudoProbeFromRun(runErr, exitCode, stderr.String(), timedOut, time.Now())
}
