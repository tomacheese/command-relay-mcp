package agent

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/backend"
)

type fixedResultBackend struct {
	startErr error
	result   backend.ExitResult
	command  string
}

func (b *fixedResultBackend) Start(opts backend.StartOptions) (backend.ProcessHandle, error) {
	b.command = opts.Command
	if b.startErr != nil {
		return nil, b.startErr
	}
	return fixedResultHandle{result: b.result}, nil
}

type fixedResultHandle struct{ result backend.ExitResult }

func (fixedResultHandle) OSPID() int                  { return 0 }
func (fixedResultHandle) Stdout() io.Reader           { return strings.NewReader("") }
func (fixedResultHandle) Stderr() io.Reader           { return strings.NewReader("") }
func (fixedResultHandle) Stdin() io.WriteCloser       { return nil }
func (h fixedResultHandle) Wait() backend.ExitResult  { return h.result }
func (fixedResultHandle) CloseIO()                    {}
func (fixedResultHandle) Terminate(graceMs int) error { return nil }

type commandedBackend struct {
	fixedResultBackend
	probe string
}

func (b *commandedBackend) ProbeCommand() string { return b.probe }

func TestProbeSandbox_UsesTheBackendsOwnProbeCommand(t *testing.T) {
	b := &commandedBackend{probe: "shell-specific probe"}
	if !ProbeSandbox(b) {
		t.Fatal("ProbeSandbox = false, want true for an exit-0 result")
	}
	if b.command != "shell-specific probe" {
		t.Fatalf("probe command = %q, want %q", b.command, "shell-specific probe")
	}
}

func TestProbeSandbox(t *testing.T) {
	cases := []struct {
		name string
		b    *fixedResultBackend
		want bool
	}{
		{"exit 0", &fixedResultBackend{}, true},
		{"non-zero exit", &fixedResultBackend{result: backend.ExitResult{ExitCode: 1}}, false},
		{"setup failed", &fixedResultBackend{result: backend.ExitResult{SandboxSetupFailed: true}}, false},
		{"wait error", &fixedResultBackend{result: backend.ExitResult{Err: errors.New("wait")}}, false},
		{"start error", &fixedResultBackend{startErr: backend.ErrSandboxSetup}, false},
	}
	for _, tc := range cases {
		if got := ProbeSandbox(tc.b); got != tc.want {
			t.Errorf("%s: ProbeSandbox = %v, want %v", tc.name, got, tc.want)
		}
		if tc.b.command != probeCommand {
			t.Errorf("%s: probe command = %q, want %q", tc.name, tc.b.command, probeCommand)
		}
	}
}

// blockingHandle blocks in Wait until Terminate releases it.
type blockingHandle struct {
	fixedResultHandle
	release   chan struct{}
	terminate atomic.Int32
}

func (h *blockingHandle) Wait() backend.ExitResult {
	<-h.release
	return backend.ExitResult{ExitCode: -1}
}

func (h *blockingHandle) Terminate(int) error {
	if h.terminate.Add(1) == 1 {
		close(h.release)
	}
	return nil
}

type blockingBackend struct {
	h          *blockingHandle
	startDelay time.Duration
}

func (b *blockingBackend) Start(backend.StartOptions) (backend.ProcessHandle, error) {
	time.Sleep(b.startDelay)
	return b.h, nil
}

func TestProbeSandbox_TimeoutTerminatesTheProbeAndReportsUnavailable(t *testing.T) {
	h := &blockingHandle{release: make(chan struct{})}
	if probeSandbox(&blockingBackend{h: h}, 50*time.Millisecond) {
		t.Fatal("probeSandbox = true, want false when the probe never exits")
	}
	if got := h.terminate.Load(); got != 1 {
		t.Fatalf("Terminate calls = %d, want 1", got)
	}
}

func TestProbeSandbox_ProbeStartedAfterTheTimeoutIsTerminated(t *testing.T) {
	h := &blockingHandle{release: make(chan struct{})}
	if probeSandbox(&blockingBackend{h: h, startDelay: 150 * time.Millisecond}, 50*time.Millisecond) {
		t.Fatal("probeSandbox = true, want false on timeout")
	}
	select {
	case <-h.release:
	case <-time.After(2 * time.Second):
		t.Fatal("a probe process started after the timeout was not terminated")
	}
	if got := h.terminate.Load(); got != 1 {
		t.Fatalf("Terminate calls = %d, want 1", got)
	}
}

func TestProbeSandbox_ExitWithinTheTimeoutStillSucceeds(t *testing.T) {
	if !probeSandbox(&fixedResultBackend{}, time.Second) {
		t.Fatal("probeSandbox = false, want true for an exit-0 result within the timeout")
	}
}
