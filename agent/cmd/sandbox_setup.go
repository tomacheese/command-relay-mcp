package main

import (
	"context"

	"command-relay-mcp/agent"
)

type sandboxSetupFunc func(context.Context, agent.Config) (*agent.Manager, bool, string)

type sandboxSetupResult struct {
	mgr       *agent.Manager
	supported bool
	reason    string
}

// setupSandboxOrStop runs setup but returns ctx.Err() as soon as ctx is done,
// so a service stop request is not held up by a slow sandbox grant (a blocking
// syscall that cannot be canceled). The abandoned setup ends with the process.
func setupSandboxOrStop(ctx context.Context, setup sandboxSetupFunc, cfg agent.Config) (*agent.Manager, bool, string, error) {
	done := make(chan sandboxSetupResult, 1)
	go func() {
		mgr, supported, reason := setup(ctx, cfg)
		done <- sandboxSetupResult{mgr, supported, reason}
	}()
	select {
	case r := <-done:
		return r.mgr, r.supported, r.reason, nil
	case <-ctx.Done():
		return nil, false, "", ctx.Err()
	}
}
