package agent

import (
	"errors"
	"io"
	"strings"
	"testing"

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
