//go:build !windows

package agent

import (
	"context"
	"testing"
	"time"

	"command-relay-mcp/internal/backend"
)

func TestManager_FinishedTTL(t *testing.T) {
	m := NewManager(backend.NewLinuxBackend([]string{"/bin/bash", "-lc"}), 1024, 1024, 90*time.Minute)
	if got := m.FinishedTTL(); got != 90*time.Minute {
		t.Fatalf("FinishedTTL = %v, want 90m", got)
	}
}

func TestFindProcess_SearchesBothManagers(t *testing.T) {
	b := backend.NewLinuxBackend([]string{"/bin/bash", "-lc"})
	mgr := NewManager(b, 1024, 1024, time.Hour)
	sandboxMgr := NewManager(b, 1024, 1024, time.Hour)
	inMgr, err := mgr.Start(backend.StartOptions{Command: "true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	inSandbox, err := sandboxMgr.Start(backend.StartOptions{Command: "true"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if rec, owner, ok := findProcess(mgr, sandboxMgr, inMgr.ID); !ok || rec != inMgr || owner != mgr {
		t.Fatalf("mgr process: rec=%v owner=%v ok=%v", rec, owner, ok)
	}
	if rec, owner, ok := findProcess(mgr, sandboxMgr, inSandbox.ID); !ok || rec != inSandbox || owner != sandboxMgr {
		t.Fatalf("sandbox process: rec=%v owner=%v ok=%v", rec, owner, ok)
	}
	if _, _, ok := findProcess(mgr, nil, inSandbox.ID); ok {
		t.Fatal("sandbox process must not be found when sandboxMgr is nil")
	}
	if _, _, ok := findProcess(mgr, sandboxMgr, "unknown"); ok {
		t.Fatal("unknown id must not be found")
	}
}

func TestProcessExists_TrueForRunningAndExitedRecordsInEitherManager(t *testing.T) {
	b := backend.NewLinuxBackend([]string{"/bin/bash", "-lc"})
	mgr := NewManager(b, 1024, 1024, time.Hour)
	sandboxMgr := NewManager(b, 1024, 1024, time.Hour)
	running, err := mgr.Start(backend.StartOptions{Command: "sleep 30"})
	if err != nil {
		t.Fatalf("Start running: %v", err)
	}
	t.Cleanup(func() { mgr.TerminateAll(100) })
	exited, err := sandboxMgr.Start(backend.StartOptions{Command: "true"})
	if err != nil {
		t.Fatalf("Start exited: %v", err)
	}
	if _, timedOut := exited.Wait(context.Background()); timedOut {
		t.Fatal("process did not exit")
	}

	if !ProcessExists(mgr, sandboxMgr, running.ID) {
		t.Error("running process must exist")
	}
	if !ProcessExists(mgr, sandboxMgr, exited.ID) {
		t.Error("exited process whose record is not yet discarded must exist")
	}
	if ProcessExists(mgr, nil, exited.ID) {
		t.Error("sandbox process must not exist when sandboxMgr is nil")
	}
	if ProcessExists(mgr, sandboxMgr, "unknown") {
		t.Error("unknown id must not exist")
	}
}
