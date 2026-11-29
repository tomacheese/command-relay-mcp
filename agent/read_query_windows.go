package agent

import "os/exec"

// configureReadQueryCommand keeps exec.CommandContext's default behaviour
// (Process.Kill on cancellation): read queries run one short-lived utility,
// and cmd.WaitDelay still bounds pipe draining.
func configureReadQueryCommand(cmd *exec.Cmd) {}
