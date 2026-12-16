package backend

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsBackend struct {
	shell []string // e.g. []string{`C:\Program Files\PowerShell\7\pwsh.exe`}
}

// NewWindowsBackend returns a ProcessBackend that wraps every command with
// the given shell invocation. Each process runs in its own Job Object with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so every managed tree dies with the
// Agent even when the Agent is killed — the counterpart of the systemd
// unit's KillMode=control-group.
func NewWindowsBackend(shell []string) ProcessBackend {
	return &windowsBackend{shell: shell}
}

type windowsHandle struct {
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr io.ReadCloser
	stdin  io.WriteCloser

	mu  sync.Mutex
	job windows.Handle // 0 once closed
}

func (w *windowsBackend) Start(opts StartOptions) (ProcessHandle, error) {
	if len(w.shell) == 0 {
		return nil, errors.New("backend: no shell configured")
	}
	attr := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	var cmd *exec.Cmd
	if isPowerShell(w.shell[0]) {
		cmd = exec.Command(w.shell[0], powerShellArgs(w.shell[1:], opts.Command)...)
	} else {
		cmd = exec.Command(w.shell[0])
		attr.CmdLine = rawCommandLine(w.shell[0], w.shell[1:], opts.Command)
	}
	cmd.SysProcAttr = attr
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	if len(opts.Env) > 0 {
		env := append([]string{}, cmd.Environ()...)
		for k, v := range opts.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	job, err := newKillOnCloseJob()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	if err := assignToJob(job, cmd.Process.Pid); err != nil {
		// A managed process must never run outside its job.
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		windows.CloseHandle(job)
		return nil, fmt.Errorf("backend: assign process %d to job object: %w", cmd.Process.Pid, err)
	}
	return &windowsHandle{cmd: cmd, stdout: stdout, stderr: stderr, stdin: stdin, job: job}, nil
}

func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("backend: create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	// The Win32 call takes a raw pointer to the struct and its size; info
	// outlives the call and the size is that of the struct passed.
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return 0, fmt.Errorf("backend: set job object limits: %w", err)
	}
	return job, nil
}

func assignToJob(job windows.Handle, pid int) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(job, proc)
}

// jobBasicAccounting mirrors JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, which
// golang.org/x/sys/windows does not define.
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// activeProcesses returns how many processes are still alive in job.
func activeProcesses(job windows.Handle) (uint32, error) {
	var info jobBasicAccounting
	// The call fills info, whose size is passed alongside the pointer.
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return info.ActiveProcesses, err
}

func (h *windowsHandle) OSPID() int            { return h.cmd.Process.Pid }
func (h *windowsHandle) Stdout() io.Reader     { return h.stdout }
func (h *windowsHandle) Stderr() io.Reader     { return h.stderr }
func (h *windowsHandle) Stdin() io.WriteCloser { return h.stdin }

func (h *windowsHandle) Wait() ExitResult {
	state, err := h.cmd.Process.Wait()
	if err != nil {
		return ExitResult{Err: fmt.Errorf("wait: %w", err)}
	}
	return ExitResult{ExitCode: state.ExitCode()}
}

// CloseIO closes the pipes and, when no process is left in the job, the job
// handle too. Descendants that outlive the shell (a daemon the command
// backgrounded) keep the handle open until Terminate or Agent exit, which
// matches Linux where only an explicit Terminate kills the process group.
func (h *windowsHandle) CloseIO() {
	_ = h.stdout.Close()
	_ = h.stderr.Close()
	_ = h.stdin.Close()

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job == 0 {
		return
	}
	if active, err := activeProcesses(h.job); err == nil && active == 0 {
		windows.CloseHandle(h.job)
		h.job = 0
	}
}

// Terminate asks console applications sharing the Agent's console to stop
// with Ctrl+Break, waits up to graceMs for the tree to exit, then kills
// whatever is left through the job. Unlike SIGTERM, the graceful step only
// reaches console applications attached to the Agent's console; under the
// service there is none, so the tree is killed immediately.
func (h *windowsHandle) Terminate(graceMs int) (int, error) {
	h.mu.Lock()
	alive := jobProcessCount(h.job)
	h.mu.Unlock()
	if h.treeGone() {
		return alive, h.closeJob()
	}
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(h.cmd.Process.Pid)); err == nil {
		deadline := time.Now().Add(time.Duration(graceMs) * time.Millisecond)
		for time.Now().Before(deadline) && !h.treeGone() {
			time.Sleep(20 * time.Millisecond)
		}
	}
	return alive, h.killJob()
}

// jobProcessCount is the number of processes alive in job: 0 for a closed
// job handle, -1 when the count cannot be read.
func jobProcessCount(job windows.Handle) int {
	if job == 0 {
		return 0
	}
	active, err := activeProcesses(job)
	if err != nil {
		return -1
	}
	return int(active)
}

func (h *windowsHandle) treeGone() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job == 0 {
		return true
	}
	active, err := activeProcesses(h.job)
	return err == nil && active == 0
}

func (h *windowsHandle) killJob() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job == 0 {
		return nil
	}
	terminateErr := windows.TerminateJobObject(h.job, 1)
	windows.CloseHandle(h.job)
	h.job = 0
	return terminateErr
}

func (h *windowsHandle) closeJob() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job != 0 {
		windows.CloseHandle(h.job)
		h.job = 0
	}
	return nil
}
