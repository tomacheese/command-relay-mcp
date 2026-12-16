//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

const (
	screenCaptureTimeout = 20 * time.Second
	pipeDrainGrace       = 2 * time.Second
	// screenHelperMaxOutput bounds what the Agent reads from the helper: the
	// image is capped at proto.MaxScreenCaptureBytes before base64 and JSON.
	screenHelperMaxOutput = 16 << 20
	noConsoleSession      = 0xFFFFFFFF
	errNoUserToken        = windows.Errno(1008) // ERROR_NO_TOKEN: nobody is logged on
	extendedStartupInfo   = 0x00080000          // EXTENDED_STARTUPINFO_PRESENT
)

// desktopSem allows one desktop action (capture or input) at a time so
// concurrent calls cannot pile up helpers.
var desktopSem = make(chan struct{}, 1)

// acquireDesktop waits for the gate until ctx ends. Nothing has been done when
// it fails, which matters for input calls that are never retried.
func acquireDesktop(ctx context.Context) (release func(), err error) {
	select {
	case desktopSem <- struct{}{}:
		return func() { <-desktopSem }, nil
	case <-ctx.Done():
		return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "another desktop action is still running"}
	}
}

// isLocalSystem reports whether the Agent runs as LocalSystem, the only
// account that may launch a process into another session.
func isLocalSystem() bool {
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && user.User.Sid.Equals(system)
}

// ScreenCaptureIsLocalSystem reports whether the Agent runs as LocalSystem,
// which is the only account whose capture path also reaches the secure
// desktop.
func ScreenCaptureIsLocalSystem() bool { return isLocalSystem() }

// ScreenCaptureUnavailableReason says why screen.capture has no capture path
// in this process, or returns "" when it has one. A user-account Agent has one
// when the resident helper is registered for logon; whether the helper runs
// right now is reported by the call itself.
func ScreenCaptureUnavailableReason() string {
	if isLocalSystem() {
		return ""
	}
	value, err := readScreenRunValue()
	exe, exeErr := os.Executable()
	if exeErr != nil {
		return "locate the Agent executable: " + exeErr.Error()
	}
	return screenCaptureReason(false, value, err, exe)
}

func platformCaptureScreen(ctx context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
	release, err := acquireDesktop(ctx)
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, screenCaptureTimeout)
	defer cancel()

	started := time.Now()
	if !isLocalSystem() {
		res, err := captureViaResident(ctx, p)
		logScreenCapture(screenStageResident, res, err, time.Since(started))
		return res, err
	}
	session := windows.WTSGetActiveConsoleSessionId()
	if session == noConsoleSession {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session to capture"}
	}

	stage := screenStageUser
	var userToken windows.Token
	if err := windows.WTSQueryUserToken(session, &userToken); err != nil {
		if !errors.Is(err, errNoUserToken) {
			return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "WTSQueryUserToken: " + err.Error()}
		}
		stage = screenStageSystem
	}

	var res proto.ScreenCaptureResult
	if stage == screenStageUser {
		res, err = runScreenHelper(ctx, userToken, p, stage)
		userToken.Close()
		if errors.Is(err, errSecureDesktopActive) {
			stage = screenStageSystem
		}
	}
	if stage == screenStageSystem {
		res, err = runSystemStage(ctx, session, p)
	}
	logScreenCapture(stage, res, err, time.Since(started))
	return res, err
}

func runSystemStage(ctx context.Context, session uint32, p screenParams) (proto.ScreenCaptureResult, error) {
	token, err := systemTokenForSession(session)
	if err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "prepare the SYSTEM token: " + err.Error()}
	}
	defer token.Close()
	return runScreenHelper(ctx, token, p, screenStageSystem)
}

// systemTokenForSession duplicates the Agent's own token as a primary token
// retargeted to session. SetTokenInformation(TokenSessionId) needs
// SeTcbPrivilege, which LocalSystem holds.
func systemTokenForSession(session uint32) (windows.Token, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE, &self); err != nil {
		return 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(self, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &dup); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	if err := windows.SetTokenInformation(dup, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		dup.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenSessionId): %w", err)
	}
	return dup, nil
}

// runScreenHelper runs a one-shot capture helper and decodes its result.
func runScreenHelper(ctx context.Context, token windows.Token, p screenParams, stage string) (proto.ScreenCaptureResult, error) {
	out, err := runHelperProcess(ctx, token, screenHelperArgs(p, stage), nil, "capture helper")
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	return decodeScreenHelperOutput(out)
}

// runHelperProcess starts this executable with token in the token's session,
// feeds stdin to it when given, reads its stdout and always waits for the
// process. Launching must happen in the Agent process itself: a child of the
// process backend sits in a Job Object, where CreateProcessAsUser is denied.
// name only words the error messages.
func runHelperProcess(ctx context.Context, token windows.Token, args []string, stdin []byte, name string) ([]byte, error) {
	fail := func(code, format string, a ...any) error {
		return &proto.RPCError{Code: code, Message: fmt.Sprintf(format, a...)}
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fail(proto.ErrCaptureFailed, "locate the Agent executable: %v", err)
	}

	inherit := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var readEnd, writeEnd windows.Handle
	if err := windows.CreatePipe(&readEnd, &writeEnd, inherit, 0); err != nil {
		return nil, fail(proto.ErrCaptureFailed, "CreatePipe: %v", err)
	}
	if err := windows.SetHandleInformation(readEnd, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		windows.CloseHandle(readEnd)
		windows.CloseHandle(writeEnd)
		return nil, fail(proto.ErrCaptureFailed, "SetHandleInformation: %v", err)
	}
	reader := os.NewFile(uintptr(readEnd), "helper-stdout")
	defer reader.Close()

	// The request travels on stdin, never on the command line, which any
	// process can read through process_snapshot.
	var stdinRead, stdinWrite windows.Handle
	if stdin != nil {
		if err := windows.CreatePipe(&stdinRead, &stdinWrite, inherit, 0); err != nil {
			windows.CloseHandle(writeEnd)
			return nil, fail(proto.ErrCaptureFailed, "CreatePipe: %v", err)
		}
		if err := windows.SetHandleInformation(stdinWrite, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			windows.CloseHandle(stdinRead)
			windows.CloseHandle(stdinWrite)
			windows.CloseHandle(writeEnd)
			return nil, fail(proto.ErrCaptureFailed, "SetHandleInformation: %v", err)
		}
	}

	proc, err := startHelperProcess(token, exe, args, stdinRead, writeEnd)
	windows.CloseHandle(writeEnd)
	if stdinRead != 0 {
		windows.CloseHandle(stdinRead)
	}
	if err != nil {
		if stdinWrite != 0 {
			windows.CloseHandle(stdinWrite)
		}
		return nil, fail(proto.ErrCaptureFailed, "%v", err)
	}
	defer windows.CloseHandle(proc)
	if stdinWrite != 0 {
		writer := os.NewFile(uintptr(stdinWrite), "helper-stdin")
		go func() {
			defer writer.Close()
			writer.Write(stdin)
		}()
	}

	type readResult struct {
		out []byte
		err error
	}
	done := make(chan readResult, 1)
	go func() {
		out, err := io.ReadAll(io.LimitReader(reader, screenHelperMaxOutput+1))
		done <- readResult{out, err}
	}()

	remaining := time.Until(deadlineOf(ctx))
	event, waitErr := windows.WaitForSingleObject(proc, uint32(max(remaining.Milliseconds(), 0)))
	if waitErr != nil || event != windows.WAIT_OBJECT_0 {
		windows.TerminateProcess(proc, 1)
		windows.WaitForSingleObject(proc, 5000)
		reader.Close()
		<-done
		return nil, fail(proto.ErrTimeout, "the %s did not finish within %s", name, screenCaptureTimeout)
	}
	var r readResult
	select {
	case r = <-done:
	case <-time.After(pipeDrainGrace):
		// A child started elsewhere in the Agent can inherit the write end
		// and keep it open after the helper exited; everything the helper
		// wrote is already buffered, so stop waiting for EOF.
		reader.Close()
		r = <-done
		if len(r.out) > 0 {
			r.err = nil
		}
	}
	if r.err != nil {
		return nil, fail(proto.ErrCaptureFailed, "read the %s output: %v", name, r.err)
	}
	if len(r.out) > screenHelperMaxOutput {
		return nil, fail(proto.ErrCaptureFailed, "the %s wrote more than %d bytes", name, screenHelperMaxOutput)
	}
	var exitCode uint32
	windows.GetExitCodeProcess(proc, &exitCode)
	if len(r.out) == 0 {
		return nil, fail(proto.ErrCaptureFailed, "the %s exited with code %d and wrote no output", name, exitCode)
	}
	return r.out, nil
}

func deadlineOf(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(screenCaptureTimeout)
}

// startHelperProcess runs exe with args as token on winsta0\default. The
// helper inherits only stdout, and stdin when it is given.
func startHelperProcess(token windows.Token, exe string, args []string, stdin, stdout windows.Handle) (windows.Handle, error) {
	cmdline, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return 0, fmt.Errorf("build the helper command line: %w", err)
	}
	exePtr, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return 0, fmt.Errorf("build the helper path: %w", err)
	}
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)

	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, token, false); err != nil {
		return 0, fmt.Errorf("CreateEnvironmentBlock: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, fmt.Errorf("NewProcThreadAttributeList: %w", err)
	}
	defer attrs.Delete()
	handles := []windows.Handle{stdout}
	if stdin != 0 {
		handles = append(handles, stdin)
	}
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), uintptr(len(handles))*unsafe.Sizeof(handles[0])); err != nil {
		return 0, fmt.Errorf("restrict inherited handles: %w", err)
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = stdin
	si.StdOutput = stdout
	si.Desktop = desktop
	si.ProcThreadAttributeList = attrs.List()

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | extendedStartupInfo)
	if err := windows.CreateProcessAsUser(token, exePtr, cmdline, nil, nil, true, flags, env, nil, &si.StartupInfo, &pi); err != nil {
		return 0, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}

func logScreenCapture(stage string, res proto.ScreenCaptureResult, err error, took time.Duration) {
	outcome := "ok desktop=" + res.Desktop
	if err != nil {
		outcome = "error: " + err.Error()
	}
	log.Printf("agent: screen capture stage=%s took=%s %s", stage, took.Round(time.Millisecond), outcome)
}

// logInputCall logs the operation and its outcome, never its parameters,
// which can hold typed text.
func logInputCall(op string, elevated bool, err error, took time.Duration) {
	outcome := "ok"
	if err != nil {
		outcome = "error: " + err.Error()
	}
	log.Printf("agent: input op=%s elevated=%t took=%s %s", op, elevated, took.Round(time.Millisecond), outcome)
}
