package agent

import (
	"errors"
	"fmt"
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
	stderr   string
	command  string
}

func (b *fixedResultBackend) Start(opts backend.StartOptions) (backend.ProcessHandle, error) {
	b.command = opts.Command
	if b.startErr != nil {
		return nil, b.startErr
	}
	return fixedResultHandle{result: b.result, stderr: b.stderr}, nil
}

type fixedResultHandle struct {
	result backend.ExitResult
	stderr string
}

func (fixedResultHandle) OSPID() int                         { return 0 }
func (fixedResultHandle) Stdout() io.Reader                  { return strings.NewReader("") }
func (h fixedResultHandle) Stderr() io.Reader                { return strings.NewReader(h.stderr) }
func (fixedResultHandle) Stdin() io.WriteCloser              { return nil }
func (h fixedResultHandle) Wait() backend.ExitResult         { return h.result }
func (fixedResultHandle) CloseIO()                           {}
func (fixedResultHandle) Terminate(graceMs int) (int, error) { return 0, nil }

type commandedBackend struct {
	fixedResultBackend
	probe string
}

func (b *commandedBackend) ProbeCommand() string { return b.probe }

func TestProbeSandbox_UsesTheBackendsOwnProbeCommand(t *testing.T) {
	b := &commandedBackend{probe: "shell-specific probe"}
	if ok, _ := ProbeSandbox(b); !ok {
		t.Fatal("ProbeSandbox = false, want true for an exit-0 result")
	}
	if b.command != "shell-specific probe" {
		t.Fatalf("probe command = %q, want %q", b.command, "shell-specific probe")
	}
}

func TestProbeSandbox(t *testing.T) {
	cases := []struct {
		name       string
		b          *fixedResultBackend
		want       bool
		wantDetail string
	}{
		{"exit 0", &fixedResultBackend{}, true, ""},
		{"exit 0 ignores stderr", &fixedResultBackend{stderr: "warning"}, true, ""},
		{"non-zero exit", &fixedResultBackend{result: backend.ExitResult{ExitCode: 1}}, false, "exit code 1 (0x1)"},
		{"negative exit code", &fixedResultBackend{result: backend.ExitResult{ExitCode: -1}}, false, "exit code -1 (0xFFFFFFFF)"},
		{"exit with stderr", &fixedResultBackend{result: backend.ExitResult{ExitCode: -1073741502}, stderr: "boom\r\n\tsecond\x00line\xff"}, false, `exit code -1073741502 (0xC0000142) stderr: "boom second line?"`},
		{"setup failed", &fixedResultBackend{result: backend.ExitResult{SandboxSetupFailed: true}}, false, "sandbox setup failed"},
		{"wait error", &fixedResultBackend{result: backend.ExitResult{Err: errors.New("lost")}}, false, "wait: lost"},
		{"wait error already prefixed", &fixedResultBackend{result: backend.ExitResult{Err: errors.New("wait: lost")}}, false, "wait: lost"},
		{"start error", &fixedResultBackend{startErr: fmt.Errorf("%w: grant window objects: access denied", backend.ErrSandboxSetup)}, false, "start: " + backend.ErrSandboxSetup.Error() + ": grant window objects: access denied"},
	}
	for _, tc := range cases {
		got, detail := ProbeSandbox(tc.b)
		if got != tc.want || detail != tc.wantDetail {
			t.Errorf("%s: ProbeSandbox = (%v, %q), want (%v, %q)", tc.name, got, detail, tc.want, tc.wantDetail)
		}
		if tc.b.command != probeCommand {
			t.Errorf("%s: probe command = %q, want %q", tc.name, tc.b.command, probeCommand)
		}
	}
}

func TestProbeSandbox_StderrExcerptIsCapped(t *testing.T) {
	b := &fixedResultBackend{result: backend.ExitResult{ExitCode: 1}, stderr: strings.Repeat("x", 5000)}
	_, detail := ProbeSandbox(b)
	want := fmt.Sprintf("exit code 1 (0x1) stderr: %q", strings.Repeat("x", probeStderrLimit))
	if detail != want {
		t.Fatalf("detail = %q, want %q", detail, want)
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

func (h *blockingHandle) Terminate(int) (int, error) {
	if h.terminate.Add(1) == 1 {
		close(h.release)
	}
	return 0, nil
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
	ok, detail := probeSandbox(&blockingBackend{h: h}, 50*time.Millisecond)
	if ok || detail != "timed out after 50ms" {
		t.Fatalf("probeSandbox = (%v, %q), want (false, timed out after 50ms)", ok, detail)
	}
	if got := h.terminate.Load(); got != 1 {
		t.Fatalf("Terminate calls = %d, want 1", got)
	}
}

func TestProbeSandbox_ProbeStartedAfterTheTimeoutIsTerminated(t *testing.T) {
	h := &blockingHandle{release: make(chan struct{})}
	if ok, _ := probeSandbox(&blockingBackend{h: h, startDelay: 150 * time.Millisecond}, 50*time.Millisecond); ok {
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
	if ok, _ := probeSandbox(&fixedResultBackend{}, time.Second); !ok {
		t.Fatal("probeSandbox = false, want true for an exit-0 result within the timeout")
	}
}
