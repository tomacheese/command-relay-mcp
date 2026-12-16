package backend

import (
	"errors"
	"io"
)

// ErrSandboxSetup marks a sandbox backend failure that happened before the
// command ran, so the command never executed. Callers report it as a sandbox
// failure, never as a plain error and never by running the command unsandboxed.
var ErrSandboxSetup = errors.New("sandbox setup failed")

// StartOptions describes a process to launch.
type StartOptions struct {
	// Command is a shell command string; the backend wraps it with the
	// configured default shell.
	Command string
	// Cwd overrides the shell's own `cd`, when non-empty.
	Cwd string
	// Env overrides/adds only these keys on top of the Agent's own
	// environment.
	Env map[string]string
}

// ExitResult is the outcome of a finished process. Err is set only when
// the exit code could not be observed.
type ExitResult struct {
	ExitCode int
	Err      error
	// SandboxSetupFailed is set only by SandboxedBackend, via an
	// out-of-band status pipe rather than ExitCode: the self-re-exec
	// child's own process image is fully replaced by the sandboxed
	// command's on success (syscall.Exec), so a reserved exit code alone
	// cannot be distinguished from the sandboxed command legitimately
	// exiting with that same code (a command's own non-zero exit is
	// never a protocol error).
	SandboxSetupFailed bool
}

// ProcessHandle represents one running (or exited) OS process tree,
// identified externally only via the Agent-issued opaque process_id;
// this handle is the OS-level counterpart.
type ProcessHandle interface {
	OSPID() int
	Stdout() io.Reader
	Stderr() io.Reader
	Stdin() io.WriteCloser
	// Wait blocks until the process exits and returns its result. Safe
	// to call from exactly one goroutine. Unlike Stdout()/Stderr()
	// being drained, it is not itself the signal to stop reading.
	Wait() ExitResult
	// CloseIO closes the Stdout()/Stderr()/Stdin() pipes. Call it once
	// Wait has returned. A concurrent reader must treat os.ErrClosed as
	// an expected side effect of this call, not an error.
	CloseIO()
	// Terminate ends the whole process tree: SIGTERM to the process
	// group, wait up to graceMs, then SIGKILL if still alive (Windows
	// kills the Job Object). alive is the number of processes in the tree
	// when termination started, or -1 when it cannot be determined; failing
	// to count never makes Terminate return an error.
	Terminate(graceMs int) (alive int, err error)
}

// ProcessBackend starts OS processes. Linux and Windows implementations
// share this interface; OS differences stay inside the backend.
type ProcessBackend interface {
	Start(opts StartOptions) (ProcessHandle, error)
}
