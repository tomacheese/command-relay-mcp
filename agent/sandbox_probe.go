package agent

import (
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"command-relay-mcp/internal/backend"
)

// sandboxProbeTimeout bounds the startup probe: a shell that never exits
// inside the sandbox must not keep the Agent from connecting.
const sandboxProbeTimeout = 30 * time.Second

// probeCommander is implemented by a backend whose shell needs a different
// probe than the platform default.
type probeCommander interface{ ProbeCommand() string }

// ProbeSandbox runs a trivial command through b (expected to be a sandboxed
// backend) once and reports whether the sandbox works end to end: it started,
// reported no setup failure, and the command exited 0 within
// sandboxProbeTimeout. A non-zero exit counts as unavailable because on
// Windows a shell that cannot start inside the container surfaces only as an
// exit code. When the probe fails, detail says why (start or setup error,
// exit code with a short stderr excerpt, or timeout); it is empty on success.
// Call this once at Agent startup and cache the result — command.read must
// not re-probe per call.
func ProbeSandbox(b backend.ProcessBackend) (ok bool, detail string) {
	return probeSandbox(b, sandboxProbeTimeout)
}

// probeStderrLimit bounds the stderr excerpt kept in a failure detail.
const probeStderrLimit = 512

// probeStderrGrace bounds how long the probe waits for the stderr pipe to
// reach EOF after the shell exited (a leftover descendant can hold it open).
const probeStderrGrace = time.Second

// cappedBuffer keeps the first probeStderrLimit bytes and discards the rest
// so the child never blocks on a full pipe.
type cappedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := probeStderrLimit - len(c.buf); room > 0 {
		c.buf = append(c.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf)
}

// oneLine makes s safe for a log line and a capability reason: invalid UTF-8
// and control characters are replaced and whitespace runs collapse.
func oneLine(s string) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// sandboxProbeFailure describes why a probe that ran did not succeed; "" means it did.
func sandboxProbeFailure(res backend.ExitResult, stderr string) string {
	switch {
	case res.Err != nil:
		msg := oneLine(res.Err.Error())
		// The backends already prefix their Wait errors.
		if !strings.HasPrefix(msg, "wait:") && !strings.HasPrefix(msg, "exit code:") {
			msg = "wait: " + msg
		}
		return msg
	case res.SandboxSetupFailed:
		return "sandbox setup failed"
	case res.ExitCode != 0:
		d := fmt.Sprintf("exit code %d (0x%X)", res.ExitCode, uint32(res.ExitCode))
		if e := oneLine(stderr); e != "" {
			d += fmt.Sprintf(" stderr: %q", e)
		}
		return d
	}
	return ""
}

type probeOutcome struct {
	ok     bool
	detail string
}

func probeSandbox(b backend.ProcessBackend, timeout time.Duration) (bool, string) {
	command := probeCommand
	if p, ok := b.(probeCommander); ok {
		command = p.ProbeCommand()
	}

	var (
		mu        sync.Mutex
		handle    backend.ProcessHandle
		abandoned bool
	)
	terminate := func(h backend.ProcessHandle) {
		if _, err := h.Terminate(1000); err != nil {
			log.Printf("agent: terminating the timed-out sandbox probe: %v", err)
		}
	}
	result := make(chan probeOutcome, 1)
	go func() {
		h, err := b.Start(backend.StartOptions{Command: command})
		if err != nil {
			result <- probeOutcome{false, "start: " + oneLine(err.Error())}
			return
		}
		mu.Lock()
		handle = h
		late := abandoned
		mu.Unlock()
		if late {
			terminate(h)
		}
		// Read stderr while the shell runs, and keep the pipe open until the
		// excerpt is collected: CloseIO closes it.
		var stderr cappedBuffer
		stderrDone := make(chan struct{})
		if r := h.Stderr(); r != nil {
			go func() {
				defer close(stderrDone)
				_, _ = io.Copy(&stderr, r)
			}()
		} else {
			close(stderrDone)
		}
		res := h.Wait()
		select {
		case <-stderrDone:
		case <-time.After(probeStderrGrace):
		}
		h.CloseIO()
		detail := sandboxProbeFailure(res, stderr.String())
		result <- probeOutcome{detail == "", detail}
	}()

	select {
	case o := <-result:
		return o.ok, o.detail
	case <-time.After(timeout):
		log.Printf("agent: sandbox probe timed out after %s", timeout)
		mu.Lock()
		abandoned = true
		h := handle
		mu.Unlock()
		if h != nil {
			terminate(h)
		}
		return false, fmt.Sprintf("timed out after %s", timeout)
	}
}
