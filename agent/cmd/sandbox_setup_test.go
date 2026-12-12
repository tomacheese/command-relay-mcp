package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"command-relay-mcp/agent"
)

func TestSetupSandboxOrStop_ReturnsSetupResultsUnchanged(t *testing.T) {
	setup := func(context.Context, agent.Config) (*agent.Manager, bool, string) { return nil, false, "why" }
	mgr, supported, reason, err := setupSandboxOrStop(context.Background(), setup, agent.Config{})
	if mgr != nil || supported || reason != "why" || err != nil {
		t.Fatalf("got (%v, %v, %q, %v), want (nil, false, \"why\", nil)", mgr, supported, reason, err)
	}
}

func TestSetupSandboxOrStop_StopRequestDoesNotWaitForSetup(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	setup := func(context.Context, agent.Config) (*agent.Manager, bool, string) {
		<-release
		return nil, true, ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)

	start := time.Now()
	_, _, _, err := setupSandboxOrStop(ctx, setup, agent.Config{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("returned after %s, want promptly after cancellation", elapsed)
	}
}
