//go:build !linux

package main

import (
	"context"

	"command-relay-mcp/agent"
)

func sandboxExecMain(args []string) bool { return false }

// setupSandbox reports the sandbox as unsupported: only the Linux Agent has
// a sandboxed command_read backend, and there is no unsandboxed fallback.
func setupSandbox(ctx context.Context, cfg agent.Config) (*agent.Manager, bool, string) {
	return nil, false, "command_read sandbox is only supported on Linux"
}
