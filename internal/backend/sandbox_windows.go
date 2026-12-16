package backend

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	procThreadAttributeHandleList           = 0x00020002
	procThreadAttributeSecurityCapabilities = 0x00020009
	procThreadAttributeJobList              = 0x0002000D
)

// securityCapabilities mirrors SECURITY_CAPABILITIES. Capabilities stays nil
// with a zero count: an AppContainer with no capabilities has no network
// access.
type securityCapabilities struct {
	AppContainerSid *windows.SID
	Capabilities    uintptr
	CapabilityCount uint32
	Reserved        uint32
}

// createProcessFn is replaced in tests to force a process-creation failure.
var createProcessFn = windows.CreateProcess

type appContainerBackend struct {
	shell   []string
	profile *AppContainerProfile
}

// NewAppContainerBackend returns the Windows ProcessBackend for command_read.
// Each command runs in an AppContainer (profile.SID, no capabilities) with a
// per-invocation scratch directory, inside its own kill-on-close Job Object.
// This backend never starts a process without the AppContainer token and has
// no unsandboxed fallback; every failure before the process exists wraps
// ErrSandboxSetup.
func NewAppContainerBackend(shell []string, profile *AppContainerProfile) ProcessBackend {
	return &appContainerBackend{shell: shell, profile: profile}
}

// ProbeCommand is the startup probe for this backend's shell. A PowerShell
// probe must use a core cmdlet: some PowerShell 7 builds start in the
// container but cannot load their core modules unless the drive root is
// readable, and a bare `exit 0` would not notice.
func (b *appContainerBackend) ProbeCommand() string {
	if isPowerShell(b.shell[0]) {
		return "$ErrorActionPreference='Stop'; Write-Output ok | Out-Null; exit 0"
	}
	return "exit 0"
}

func setupError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrSandboxSetup, fmt.Sprintf(format, args...))
}

type appContainerHandle struct {
	stdout     *os.File
	stderr     *os.File
	stdin      *os.File
	pid        uint32
	scratchDir string

	mu      sync.Mutex
	process windows.Handle // 0 once closed
	job     windows.Handle // 0 once closed
}

func (b *appContainerBackend) Start(opts StartOptions) (ProcessHandle, error) {
	if len(b.shell) == 0 {
		return nil, setupError("no shell configured")
	}
	shellPath, err := exec.LookPath(b.shell[0])
	if err != nil {
		return nil, setupError("find shell %q: %v", b.shell[0], err)
	}
	// A NUL would end an environment entry early (and panics the UTF-16
	// conversion), so it is rejected before anything is created.
	for k, v := range opts.Env {
		if strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) {
			return nil, setupError("environment variable %q contains a NUL character", k)
		}
	}

	scratchDir, err := os.MkdirTemp("", "rc-sandbox-")
	if err != nil {
		return nil, setupError("create scratch directory: %v", err)
	}
	h, err := b.launch(opts, shellPath, scratchDir)
	if err != nil {
		if rmErr := os.RemoveAll(scratchDir); rmErr != nil {
			log.Printf("backend: failed to remove sandbox scratch dir %s: %v", scratchDir, rmErr)
		}
		return nil, err
	}
	return h, nil
}

func (b *appContainerBackend) launch(opts StartOptions, shellPath, scratchDir string) (*appContainerHandle, error) {
	sid := b.profile.SID
	if err := GrantPathAccess(scratchDir, sid, ScratchAccessMask, true); err != nil {
		return nil, setupError("grant scratch directory: %v", err)
	}
	if err := GrantWindowObjects(sid); err != nil {
		return nil, setupError("grant window objects: %v", err)
	}
	if err := GrantNullDevice(sid); err != nil {
		return nil, setupError("grant null device: %v", err)
	}

	var closers []windows.Handle
	defer func() {
		for _, c := range closers {
			windows.CloseHandle(c)
		}
	}()
	inheritable := &windows.SecurityAttributes{InheritHandle: 1}
	inheritable.Length = uint32(unsafe.Sizeof(*inheritable))
	newPipe := func(parentEnd, childEnd *windows.Handle, parentReads bool) error {
		var r, w windows.Handle
		if err := windows.CreatePipe(&r, &w, inheritable, 0); err != nil {
			return err
		}
		closers = append(closers, r, w)
		if parentReads {
			*parentEnd, *childEnd = r, w
		} else {
			*parentEnd, *childEnd = w, r
		}
		return windows.SetHandleInformation(*parentEnd, windows.HANDLE_FLAG_INHERIT, 0)
	}
	var stdinParent, stdinChild, stdoutParent, stdoutChild, stderrParent, stderrChild windows.Handle
	if err := newPipe(&stdinParent, &stdinChild, false); err != nil {
		return nil, setupError("create stdin pipe: %v", err)
	}
	if err := newPipe(&stdoutParent, &stdoutChild, true); err != nil {
		return nil, setupError("create stdout pipe: %v", err)
	}
	if err := newPipe(&stderrParent, &stderrChild, true); err != nil {
		return nil, setupError("create stderr pipe: %v", err)
	}

	job, err := newKillOnCloseJob()
	if err != nil {
		return nil, setupError("%v", err)
	}
	jobOwned := true
	defer func() {
		if jobOwned {
			windows.CloseHandle(job)
		}
	}()

	attrs, err := windows.NewProcThreadAttributeList(3)
	if err != nil {
		return nil, setupError("create attribute list: %v", err)
	}
	defer attrs.Delete()
	caps := securityCapabilities{AppContainerSid: sid}
	stdHandles := []windows.Handle{stdinChild, stdoutChild, stderrChild}
	// The job-list attribute puts the process in its job at creation, so it
	// never runs outside the job; there is no assign-afterwards fallback.
	for _, attr := range []struct {
		id    uintptr
		value unsafe.Pointer
		size  uintptr
	}{
		{procThreadAttributeSecurityCapabilities, unsafe.Pointer(&caps), unsafe.Sizeof(caps)},
		{procThreadAttributeHandleList, unsafe.Pointer(&stdHandles[0]), uintptr(len(stdHandles)) * unsafe.Sizeof(stdHandles[0])},
		{procThreadAttributeJobList, unsafe.Pointer(&job), unsafe.Sizeof(job)},
	} {
		if err := attrs.Update(attr.id, attr.value, attr.size); err != nil {
			return nil, setupError("set process attribute 0x%x: %v", attr.id, err)
		}
	}

	startup := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	startup.Flags = windows.STARTF_USESTDHANDLES
	startup.StdInput, startup.StdOutput, startup.StdErr = stdinChild, stdoutChild, stderrChild

	cmdLine := b.commandLine(shellPath, opts.Command)
	cmdLinePtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return nil, setupError("encode command line: %v", err)
	}
	shellPtr, err := windows.UTF16PtrFromString(shellPath)
	if err != nil {
		return nil, setupError("encode shell path: %v", err)
	}
	envBlock := environmentBlock(mergeEnv(os.Environ(), sandboxEnv(opts.Env, scratchDir)))
	var cwdPtr *uint16
	if opts.Cwd != "" {
		if cwdPtr, err = windows.UTF16PtrFromString(opts.Cwd); err != nil {
			return nil, setupError("encode working directory: %v", err)
		}
	}

	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)
	if err := createProcessFn(shellPtr, cmdLinePtr, nil, nil, true, flags, &envBlock[0], cwdPtr, &startup.StartupInfo, &pi); err != nil {
		return nil, setupError("create process in AppContainer: %v", err)
	}
	windows.CloseHandle(pi.Thread)
	jobOwned = false

	h := &appContainerHandle{pid: pi.ProcessId, scratchDir: scratchDir, process: pi.Process, job: job}
	h.stdin = os.NewFile(uintptr(stdinParent), "sandbox-stdin")
	h.stdout = os.NewFile(uintptr(stdoutParent), "sandbox-stdout")
	h.stderr = os.NewFile(uintptr(stderrParent), "sandbox-stderr")
	// The parent ends now belong to the os.File values.
	closers = removeHandles(closers, stdinParent, stdoutParent, stderrParent)
	return h, nil
}

func removeHandles(all []windows.Handle, drop ...windows.Handle) []windows.Handle {
	kept := all[:0]
	for _, c := range all {
		skip := false
		for _, d := range drop {
			if c == d {
				skip = true
			}
		}
		if !skip {
			kept = append(kept, c)
		}
	}
	return kept
}

// scratchDirEnvVar tells the command where its scratch directory is. Windows
// forces TEMP and TMP of an AppContainer process to the profile's own
// (read-only, see RestrictProfileStorage) temp folder, so unlike on Linux they
// cannot be pointed at the scratch directory. The shell runs with
// -NoProfile, so no HOME symlinks are needed either.
const scratchDirEnvVar = "RC_SANDBOX_SCRATCH_DIR"

func sandboxEnv(extra map[string]string, scratchDir string) map[string]string {
	env := make(map[string]string, len(extra)+1)
	for k, v := range extra {
		// Windows compares names case-insensitively, so a caller's differently
		// cased name must not compete with the scratch variable.
		if !strings.EqualFold(k, scratchDirEnvVar) {
			env[k] = v
		}
	}
	env[scratchDirEnvVar] = scratchDir
	return env
}

func (b *appContainerBackend) commandLine(shellPath, command string) string {
	if isPowerShell(b.shell[0]) {
		parts := []string{quoteWindowsArg(shellPath)}
		for _, a := range powerShellArgsWithPreamble(b.shell[1:], command, constrainedLanguagePreamble) {
			parts = append(parts, quoteWindowsArg(a))
		}
		return strings.Join(parts, " ")
	}
	return rawCommandLine(shellPath, b.shell[1:], command)
}

// environmentBlock encodes entries as a UTF-16 environment block: each entry
// NUL-terminated and one more NUL at the end, so the result always has an
// element to take the address of.
func environmentBlock(entries []string) []uint16 {
	var block []uint16
	for _, e := range entries {
		block = append(block, windows.StringToUTF16(e)...)
	}
	return append(block, 0)
}

func (h *appContainerHandle) OSPID() int            { return int(h.pid) }
func (h *appContainerHandle) Stdout() io.Reader     { return h.stdout }
func (h *appContainerHandle) Stderr() io.Reader     { return h.stderr }
func (h *appContainerHandle) Stdin() io.WriteCloser { return h.stdin }

// Wait returns the command's exit code, then kills anything it left running
// in the job and removes the scratch directory: the scratch area is
// ephemeral, so no descendant may outlive it.
func (h *appContainerHandle) Wait() ExitResult {
	h.mu.Lock()
	process := h.process
	h.mu.Unlock()

	event, waitErr := windows.WaitForSingleObject(process, windows.INFINITE)
	var code uint32
	var codeErr error
	if waitErr == nil && event == windows.WAIT_OBJECT_0 {
		codeErr = windows.GetExitCodeProcess(process, &code)
	} else if waitErr == nil {
		waitErr = fmt.Errorf("unexpected wait result %d", event)
	}

	_ = h.killJob()
	h.mu.Lock()
	windows.CloseHandle(h.process)
	h.process = 0
	h.mu.Unlock()
	h.removeScratch()

	if waitErr != nil {
		return ExitResult{Err: fmt.Errorf("wait: %w", waitErr)}
	}
	if codeErr != nil {
		return ExitResult{Err: fmt.Errorf("exit code: %w", codeErr)}
	}
	return ExitResult{ExitCode: int(code)}
}

// removeScratch retries briefly because a file the just-killed tree held open
// can stay locked for a moment.
func (h *appContainerHandle) removeScratch() {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.RemoveAll(h.scratchDir); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("backend: failed to remove sandbox scratch dir %s: %v", h.scratchDir, err)
}

func (h *appContainerHandle) CloseIO() {
	_ = h.stdout.Close()
	_ = h.stderr.Close()
	_ = h.stdin.Close()
}

// Terminate kills the whole job. There is no graceful step: an AppContainer
// child has no console shared with the Agent to receive Ctrl+Break on, so
// graceMs is not used.
func (h *appContainerHandle) Terminate(graceMs int) (int, error) {
	h.mu.Lock()
	alive := jobProcessCount(h.job)
	h.mu.Unlock()
	return alive, h.killJob()
}

func (h *appContainerHandle) killJob() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job == 0 {
		return nil
	}
	err := windows.TerminateJobObject(h.job, 1)
	windows.CloseHandle(h.job)
	h.job = 0
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// The job already ended with its last process.
		return nil
	}
	return err
}
