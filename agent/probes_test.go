package agent

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

var probeNow = time.Date(2026, 12, 16, 1, 2, 3, 0, time.UTC)

const probeNowText = "2026-12-16T01:02:03Z"

func TestSudoProbeFromRun(t *testing.T) {
	exitErr := &exec.ExitError{}
	cases := []struct {
		name     string
		runErr   error
		exitCode int
		stderr   string
		timedOut bool
		want     proto.Probe
	}{
		{"exit 0", nil, 0, "", false, proto.Probe{Value: "available"}},
		{"password required", exitErr, 1, "\n sudo: a password is required\nsecond line", false, proto.Probe{Value: "unavailable", Reason: "sudo: a password is required"}},
		{"interactive authentication", exitErr, 1, "sudo: interactive authentication is required", false, proto.Probe{Value: "unavailable", Reason: "sudo: interactive authentication is required"}},
		{"status 1 without message", exitErr, 1, "  \n", false, proto.Probe{Value: "unavailable", Reason: "sudo -n true exited with status 1"}},
		{"not found", errSudoNotFound, -1, "", false, proto.Probe{Value: "unavailable", Reason: "sudo not found on PATH"}},
		{"timeout", errors.New("signal: killed"), -1, "", true, proto.Probe{Value: "unknown", Reason: "sudo -n true did not finish within 10s"}},
		{"unexpected exit code", exitErr, 2, "usage", false, proto.Probe{Value: "unknown", Reason: "sudo -n true: " + exitErr.Error()}},
		{"killed by signal", exitErr, -1, "", false, proto.Probe{Value: "unknown", Reason: "sudo -n true: " + exitErr.Error()}},
		{"start error", errors.New("fork/exec /usr/bin/sudo: permission denied"), -1, "", false, proto.Probe{Value: "unknown", Reason: "sudo -n true: fork/exec /usr/bin/sudo: permission denied"}},
	}
	for _, c := range cases {
		c.want.MeasuredAt = probeNowText
		if got := sudoProbeFromRun(c.runErr, c.exitCode, c.stderr, c.timedOut, probeNow); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSudoProbeReasonIsBounded(t *testing.T) {
	got := sudoProbeFromRun(&exec.ExitError{}, 1, strings.Repeat("x", 1000), false, probeNow)
	if len(got.Reason) != probeReasonMaxBytes {
		t.Fatalf("reason length = %d, want %d", len(got.Reason), probeReasonMaxBytes)
	}
}

func TestSessionProbe(t *testing.T) {
	wtsErr := errors.New("WTSQuerySessionInformation: access denied")
	cases := []struct {
		name          string
		consoleExists bool
		user          string
		userErr       error
		remote        bool
		want          proto.Probe
	}{
		{"wts error wins", true, "alice", wtsErr, true, proto.Probe{Value: "unknown", Reason: wtsErr.Error()}},
		{"user at console", true, "alice", nil, false, proto.Probe{Value: "console"}},
		{"user at console with remote active", true, "alice", nil, true, proto.Probe{Value: "console"}},
		{"no console and no remote", false, "", nil, false, proto.Probe{Value: "none", Reason: "the machine has no console session"}},
		{"remote without console", false, "", nil, true, proto.Probe{Value: "remote", Reason: "nobody is logged on to the console session and a remote session is active"}},
		{"remote with logon screen console", true, "", nil, true, proto.Probe{Value: "remote", Reason: "nobody is logged on to the console session and a remote session is active"}},
		{"logon screen", true, "", nil, false, proto.Probe{Value: "logon_screen", Reason: "nobody is logged on to the console session"}},
	}
	for _, c := range cases {
		c.want.MeasuredAt = probeNowText
		if got := sessionProbe(c.consoleExists, c.user, c.userErr, c.remote, probeNow); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestScreenScopeProbe(t *testing.T) {
	helperErr := errors.New("pipe: access denied")
	const notRegistered = "the screen capture helper is not registered for logon"
	cases := []struct {
		name string
		in   screenScopeInput
		want proto.Probe
	}{
		{"system console user", screenScopeInput{LocalSystem: true, Session: "console", ConsoleExists: true}, proto.Probe{Value: "normal_and_secure"}},
		{"system logon screen", screenScopeInput{LocalSystem: true, Session: "logon_screen", ConsoleExists: true}, proto.Probe{Value: "secure_only", Reason: "nobody is logged on, so only the logon screen is captured"}},
		{"system no console", screenScopeInput{LocalSystem: true, Session: "none"}, proto.Probe{Value: "none", Reason: "the machine has no console session to capture"}},
		{"system remote with console", screenScopeInput{LocalSystem: true, Session: "remote", ConsoleExists: true}, proto.Probe{Value: "secure_only", Reason: "the console session is at the logon screen"}},
		{"system remote without console", screenScopeInput{LocalSystem: true, Session: "remote"}, proto.Probe{Value: "none", Reason: "the machine has no console session to capture"}},
		{"system session unknown", screenScopeInput{LocalSystem: true, Session: "unknown", SessionReason: "boom"}, proto.Probe{Value: "unknown", Reason: "interactive session unknown: boom"}},
		{"user not registered", screenScopeInput{RegistrationReason: notRegistered, Session: "console", ConsoleExists: true}, proto.Probe{Value: "none", Reason: notRegistered}},
		{"user registered, helper reachable", screenScopeInput{Session: "console", ConsoleExists: true, HelperReachable: true}, proto.Probe{Value: "normal"}},
		{"user registered, helper absent", screenScopeInput{Session: "console", ConsoleExists: true}, proto.Probe{Value: "none", Reason: "the capture helper is not running in the console session"}},
		{"user registered, helper check failed", screenScopeInput{Session: "console", ConsoleExists: true, HelperErr: helperErr}, proto.Probe{Value: "unknown", Reason: "capture helper check failed: pipe: access denied"}},
		{"user at logon screen", screenScopeInput{Session: "logon_screen", ConsoleExists: true}, proto.Probe{Value: "none", Reason: "the interactive session is logon_screen, and a user-account Agent captures only a logged-on console desktop"}},
		{"user session unknown", screenScopeInput{Session: "unknown", SessionReason: "boom"}, proto.Probe{Value: "unknown", Reason: "interactive session unknown: boom"}},
	}
	for _, c := range cases {
		c.want.MeasuredAt = probeNowText
		if got := screenScopeProbe(c.in, probeNow); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestProberCachesAndSignalsEveryPass(t *testing.T) {
	var runs atomic.Int32
	p := NewProber(func(context.Context) proto.Probes {
		n := runs.Add(1)
		v := proto.SudoUnavailable
		if n > 1 {
			v = proto.SudoAvailable
		}
		return proto.Probes{Sudo: &proto.Probe{Value: v, MeasuredAt: probeNowText}}
	})
	p.interval = 10 * time.Millisecond

	p.Measure(context.Background())
	if got := p.Snapshot().Sudo.Value; got != proto.SudoUnavailable {
		t.Fatalf("snapshot after Measure = %q, want unavailable", got)
	}
	for range 50 {
		_ = p.Snapshot()
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("collector runs after Measure and 50 Snapshots = %d, want 1", got)
	}
	select {
	case <-p.Changes():
	default:
		t.Fatal("Measure did not signal Changes")
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	select {
	case <-p.Changes():
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not measure after one interval")
	}
	cancel()
	<-done
	if got := p.Snapshot().Sudo.Value; got != proto.SudoAvailable {
		t.Fatalf("snapshot after refresh = %q, want available", got)
	}
	if runs.Load() < 2 {
		t.Fatalf("collector runs = %d, want at least 2", runs.Load())
	}
}
