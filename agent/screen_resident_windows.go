//go:build windows

package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

const (
	// residentFirstInstanceRetry exceeds the longest request the helper being
	// replaced can be serving (read, capture, write and flush budgets added up),
	// so a hand-over waits for one in flight.
	residentFirstInstanceRetry = 90 * time.Second
	residentRetryInterval      = 500 * time.Millisecond
	residentConnectFailures    = 5
	residentConnectBackoff     = time.Second
	residentReadTimeout        = 5 * time.Second
	residentCaptureTimeout     = 20 * time.Second
	residentWriteTimeout       = 20 * time.Second
	residentWatchInterval      = 5 * time.Second
	residentPipeBuffer         = 64 << 10
)

var procFreeConsole = kernel32.NewProc("FreeConsole")

var errResidentAlreadyRunning = errors.New("another screen capture helper owns the pipe")

// RunScreenResident is the entry point of the resident screen and input helper: args
// is os.Args[1:], starting with ScreenResidentArg. It returns the process exit
// code.
func RunScreenResident(args []string) int {
	// A Run-key launch of this console-subsystem binary opens a console window.
	procFreeConsole.Call()

	exe, err := os.Executable()
	if err != nil {
		log.Printf("agent: screen helper: locate the executable: %v", err)
		return 1
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		log.Printf("agent: screen helper: ProcessIdToSessionId: %v", err)
		return 1
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchResidentExecutable(ctx, exe, residentWatchInterval, func() error { return startResidentHelper(exe) }, cancel)

	err = serveScreenResident(ctx, screenPipeName(session), residentFirstInstanceRetry, residentCapture)
	switch {
	case err == nil || errors.Is(err, errResidentAlreadyRunning):
		return 0
	default:
		log.Printf("agent: screen helper: %v", err)
		return 1
	}
}

// startResidentHelper starts exe again, detached, so the helper of a replaced
// binary is taken over by one that runs the new image.
func startResidentHelper(exe string) error {
	cmd := exec.Command(exe, ScreenResidentArg)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.DETACHED_PROCESS}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func residentCapture(p screenParams) (proto.ScreenCaptureResult, error) {
	return captureScreenStage(p, screenStageUser)
}

// createScreenPipe creates the resident helper's pipe, open to its own user
// and SYSTEM.
func createScreenPipe(name string) (windows.Handle, error) {
	user, err := ownUserSID()
	if err != nil {
		return 0, err
	}
	return createPipe(name, screenPipeSDDL(user.String()))
}

// createPipe creates the single pipe instance. FILE_FLAG_FIRST_PIPE_INSTANCE
// makes creation fail when the name is already taken, so a squatter cannot
// receive requests meant for this server.
func createPipe(name, sddl string) (windows.Handle, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return 0, fmt.Errorf("build the pipe security descriptor: %w", err)
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, fmt.Errorf("build the pipe name: %w", err)
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	handle, err := windows.CreateNamedPipe(
		namePtr,
		windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1, residentPipeBuffer, residentPipeBuffer, 0, sa)
	if err != nil {
		return 0, err
	}
	return handle, nil
}

// createScreenPipeWithRetry waits for the previous helper to release the name
// during a hand-over to a replaced binary.
func createScreenPipeWithRetry(ctx context.Context, name string, budget time.Duration) (windows.Handle, error) {
	user, err := ownUserSID()
	if err != nil {
		return 0, err
	}
	return createPipeWithRetry(ctx, name, screenPipeSDDL(user.String()), budget)
}

func createPipeWithRetry(ctx context.Context, name, sddl string, budget time.Duration) (windows.Handle, error) {
	deadline := time.Now().Add(budget)
	for {
		handle, err := createPipe(name, sddl)
		if err == nil {
			return handle, nil
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return 0, fmt.Errorf("create the pipe %s: %w", name, err)
		}
		if time.Until(deadline) <= 0 {
			return 0, errResidentAlreadyRunning
		}
		select {
		case <-ctx.Done():
			return 0, nil
		case <-time.After(residentRetryInterval):
		}
	}
}

// serveScreenResident serves one client at a time on pipeName until ctx ends.
// The one pipe instance is kept for the whole run, so the name is never free
// for another process in between clients.
func serveScreenResident(ctx context.Context, pipeName string, firstInstanceBudget time.Duration, capture func(screenParams) (proto.ScreenCaptureResult, error)) error {
	pipe, err := createScreenPipeWithRetry(ctx, pipeName, firstInstanceBudget)
	if err != nil {
		return err
	}
	if pipe == 0 {
		return nil
	}
	return serveScreenPipe(ctx, pipe, capture)
}

// serveScreenPipe serves screen helper clients on pipe, which it closes on
// return.
func serveScreenPipe(ctx context.Context, pipe windows.Handle, capture func(screenParams) (proto.ScreenCaptureResult, error)) error {
	return serveNamedPipe(ctx, pipe, func() { serveScreenConnection(pipe, capture) })
}

// serveNamedPipe runs serve for one client at a time on pipe, which it closes
// on return. serve runs with a client connected and the pipe is disconnected
// after it returns.
func serveNamedPipe(ctx context.Context, pipe windows.Handle, serve func()) error {
	defer windows.CloseHandle(pipe)

	done := make(chan struct{})
	defer close(done)
	go func() {
		// CancelIoEx only reaches an operation that is already pending, so it
		// repeats until the loop has returned.
		select {
		case <-ctx.Done():
		case <-done:
			return
		}
		for {
			windows.CancelIoEx(pipe, nil)
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()

	failures := 0
	for ctx.Err() == nil {
		if err := windows.ConnectNamedPipe(pipe, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			if ctx.Err() != nil {
				return nil
			}
			// One failed connect must not end a helper that only restarts at the
			// next logon; a handle that keeps failing is a real fault.
			failures++
			if failures >= residentConnectFailures {
				return fmt.Errorf("ConnectNamedPipe failed %d times in a row: %w", failures, err)
			}
			windows.DisconnectNamedPipe(pipe)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(residentConnectBackoff):
			}
			continue
		}
		failures = 0
		serve()
		windows.DisconnectNamedPipe(pipe)
	}
	return nil
}

// isPipeEnd reports whether a read failed because the other side has closed or
// disconnected the pipe. After the server's DisconnectNamedPipe a client sees
// ERROR_PIPE_NOT_CONNECTED as well as ERROR_BROKEN_PIPE.
func isPipeEnd(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED)
}

// ioWithTimeout cancels the I/O on handle once fn has run for d, and reports
// whether fn failed because of it. fn may issue several I/O calls, and a cancel
// only reaches one that is pending, so it repeats until fn returns. It returns
// only after the canceller has stopped, so a cancel cannot land on the
// caller's next operation.
func ioWithTimeout(handle windows.Handle, d time.Duration, fn func() error) (timedOut bool, err error) {
	if d <= 0 {
		return true, nil
	}
	var expired atomic.Bool
	finished := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-finished:
			return
		case <-timer.C:
		}
		expired.Store(true)
		for {
			windows.CancelIoEx(handle, nil)
			select {
			case <-finished:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	err = fn()
	close(finished)
	<-stopped
	return err != nil && expired.Load(), err
}

func serveScreenConnection(pipe windows.Handle, capture func(screenParams) (proto.ScreenCaptureResult, error)) {
	line, err := readScreenRequestLine(pipe, residentReadTimeout)
	if err != nil {
		log.Printf("agent: screen helper: read the request: %v", err)
		return
	}
	var env screenHelperEnvelope
	req, rpcErr := parseHelperRequest(line)
	switch {
	case rpcErr != nil:
		e := screenHelperErrorFor(rpcErr)
		env.Error = &e
	case req.Op != helperOpCapture:
		env = runResidentInput(req)
	default:
		if res, err := runScreenCapture(capture, req.Capture, residentCaptureTimeout); err != nil {
			e := screenHelperErrorFor(err)
			env.Error = &e
		} else {
			env.Result = &res
		}
	}
	payload, err := json.Marshal(env)
	if err != nil {
		log.Printf("agent: screen helper: encode the response: %v", err)
		return
	}
	respondOnPipe(pipe, payload)
}

// respondOnPipe writes payload and waits for the client to read it.
func respondOnPipe(pipe windows.Handle, payload []byte) {
	if err := writeAll(pipe, payload, residentWriteTimeout); err != nil {
		log.Printf("agent: screen helper: write the response: %v", err)
		return
	}
	// Flush waits until the client has read everything, and CancelIoEx does not
	// reach it, so it runs aside: the caller's DisconnectNamedPipe ends it.
	flushed := make(chan struct{})
	go func() {
		windows.FlushFileBuffers(pipe)
		close(flushed)
	}()
	select {
	case <-flushed:
	case <-time.After(residentWriteTimeout):
		log.Printf("agent: screen helper: the client did not read the response within %s", residentWriteTimeout)
	}
}

// readScreenRequestLine reads up to one newline, or one byte past the largest
// request any operation accepts so parseHelperRequest reports an oversize
// request. A client that closes without
// sending anything is an error with no response.
func readScreenRequestLine(pipe windows.Handle, budget time.Duration) ([]byte, error) {
	var line []byte
	chunk := make([]byte, 4096)
	// One budget for the whole line, so a client cannot hold the single pipe by
	// sending a byte at a time.
	deadline := time.Now().Add(budget)
	for len(line) <= proto.InputRequestMaxBytes && !bytes.Contains(line, []byte{'\n'}) {
		var n uint32
		buf := chunk[:min(len(chunk), proto.InputRequestMaxBytes+1-len(line))]
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("no complete request within %s", budget)
		}
		timedOut, err := ioWithTimeout(pipe, remaining, func() error {
			return windows.ReadFile(pipe, buf, &n, nil)
		})
		line = append(line, chunk[:n]...)
		if timedOut {
			return nil, fmt.Errorf("no complete request within %s", budget)
		}
		if err != nil {
			if isPipeEnd(err) && len(line) > 0 {
				break
			}
			return nil, err
		}
	}
	return line, nil
}

// desktopInFlight is set from the start of a desktop action (capture or
// input) until it returns, even when its caller gave up on it.
var desktopInFlight atomic.Bool

// runScreenCapture bounds a capture that blocks in system calls. A capture
// that outlives the timeout keeps its own goroutine and OS thread until it
// returns, so a new one is refused meanwhile instead of piling up behind a
// hung call.
func runScreenCapture(capture func(screenParams) (proto.ScreenCaptureResult, error), p screenParams, timeout time.Duration) (proto.ScreenCaptureResult, error) {
	if !desktopInFlight.CompareAndSwap(false, true) {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "the previous capture is still running"}
	}
	type outcome struct {
		res proto.ScreenCaptureResult
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		res, err := capture(p)
		desktopInFlight.Store(false)
		ch <- outcome{res, err}
	}()
	select {
	case o := <-ch:
		return o.res, o.err
	case <-time.After(timeout):
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: fmt.Sprintf("the capture did not finish within %s", timeout)}
	}
}

func writeAll(handle windows.Handle, data []byte, timeout time.Duration) error {
	timedOut, err := ioWithTimeout(handle, timeout, func() error {
		for len(data) > 0 {
			var n uint32
			if err := windows.WriteFile(handle, data, &n, nil); err != nil {
				return err
			}
			data = data[n:]
		}
		return nil
	})
	if timedOut {
		return fmt.Errorf("the write did not finish within %s", timeout)
	}
	return err
}

// inputOnDesktop is a seam so tests can serve input operations without a
// desktop.
var inputOnDesktop = runInputOnDesktop

// inputHelperGrace is how long past its own deadline the helper waits for an
// input operation that does not return, still below the Agent's bound.
const inputHelperGrace = time.Second

// runResidentInput runs one input operation in the resident helper. Unlike a
// capture it is never abandoned while it may still be typing: it stops itself
// at its deadline, and the wait here only guards against a hung system call.
func runResidentInput(req helperRequest) screenHelperEnvelope {
	if !desktopInFlight.CompareAndSwap(false, true) {
		return inputEnvelope(nil, inputFailed("the previous desktop action is still running"))
	}
	type outcome struct {
		res any
		err error
	}
	ch := make(chan outcome, 1)
	deadline := time.Now().Add(proto.InputHelperDeadline)
	go func() {
		res, err := inputOnDesktop(req, deadline)
		desktopInFlight.Store(false)
		ch <- outcome{res, err}
	}()
	select {
	case o := <-ch:
		return inputEnvelope(o.res, o.err)
	case <-time.After(proto.InputHelperDeadline + inputHelperGrace):
		return inputEnvelope(nil, inputFailed("the input operation did not return within %s", proto.InputHelperDeadline+inputHelperGrace))
	}
}
