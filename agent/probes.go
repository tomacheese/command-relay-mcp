package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	measureInterval = 5 * time.Minute
	// measureTimeout bounds the sudo probe, the only one that spawns a process.
	measureTimeout = 10 * time.Second
	// probeReasonMaxBytes keeps an OS message from filling devices_list.
	probeReasonMaxBytes = 256
)

// ProbeSource is what Connection reports as the Agent's measured probes.
type ProbeSource interface {
	Snapshot() proto.Probes
	// Changes is signaled after every measurement pass. A signal may be
	// stale; receivers re-read Snapshot.
	Changes() <-chan struct{}
}

// Prober caches the latest probes so nothing on the request path measures.
type Prober struct {
	collect  func(context.Context) proto.Probes
	interval time.Duration

	mu      sync.Mutex
	probes  proto.Probes
	changes chan struct{}
}

func NewProber(collect func(context.Context) proto.Probes) *Prober {
	return &Prober{collect: collect, interval: measureInterval, changes: make(chan struct{}, 1)}
}

// Measure runs one pass, stores the result and signals Changes.
func (p *Prober) Measure(ctx context.Context) {
	next := p.collect(ctx)
	p.mu.Lock()
	prev := p.probes
	p.probes = next
	p.mu.Unlock()
	logProbeChanges(prev, next)
	select {
	case p.changes <- struct{}{}:
	default:
	}
}

// Run measures every interval until ctx is done. It does not measure on
// entry: the caller's initial Measure is the first pass.
func (p *Prober) Run(ctx context.Context) {
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.Measure(ctx)
		}
	}
}

func (p *Prober) Snapshot() proto.Probes {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.probes
}

func (p *Prober) Changes() <-chan struct{} { return p.changes }

func logProbeChanges(prev, next proto.Probes) {
	for _, c := range []struct {
		name       string
		prev, next *proto.Probe
	}{
		{"sudo", prev.Sudo, next.Sudo},
		{"interactive_session", prev.InteractiveSession, next.InteractiveSession},
		{"screen_capture_scope", prev.ScreenCaptureScope, next.ScreenCaptureScope},
		{"elevated_input", prev.ElevatedInput, next.ElevatedInput},
	} {
		if c.next == nil || (c.prev != nil && c.prev.Value == c.next.Value && c.prev.Reason == c.next.Reason) {
			continue
		}
		if c.next.Reason == "" {
			log.Printf("agent: probe %s: %s", c.name, c.next.Value)
		} else {
			log.Printf("agent: probe %s: %s (%s)", c.name, c.next.Value, c.next.Reason)
		}
	}
}

func newProbe(value, reason string, now time.Time) proto.Probe {
	return proto.Probe{Value: value, Reason: reason, MeasuredAt: now.UTC().Format(time.RFC3339)}
}

func firstLine(s string, max int) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			line = oneLine(line)
			if len(line) > max {
				line = strings.ToValidUTF8(line[:max], "")
			}
			return line
		}
	}
	return ""
}

// sudoProbeFromRun maps the outcome of `sudo -n true`. exitCode is meaningful
// only when runErr is an exit error. Exit status 1 covers both "a password is
// required" and "not permitted", and a caller must treat both as no sudo.
func sudoProbeFromRun(runErr error, exitCode int, stderr string, timedOut bool, now time.Time) proto.Probe {
	switch {
	case timedOut:
		return newProbe(proto.ProbeUnknown, fmt.Sprintf("sudo -n true did not finish within %s", measureTimeout), now)
	case runErr == nil:
		return newProbe(proto.SudoAvailable, "", now)
	case errors.Is(runErr, errSudoNotFound):
		return newProbe(proto.SudoUnavailable, "sudo not found on PATH", now)
	}
	var exit interface{ ExitCode() int }
	if errors.As(runErr, &exit) && exitCode == 1 {
		reason := firstLine(stderr, probeReasonMaxBytes)
		if reason == "" {
			reason = "sudo -n true exited with status 1"
		}
		return newProbe(proto.SudoUnavailable, reason, now)
	}
	return newProbe(proto.ProbeUnknown, firstLine("sudo -n true: "+runErr.Error(), probeReasonMaxBytes), now)
}

var errSudoNotFound = errors.New("sudo not found")

// sessionProbe describes who the screen belongs to. Evaluation order: a failed
// WTS query, a logged-on console user, no console and no remote session, an
// active remote session, then a console at the logon screen.
func sessionProbe(consoleExists bool, consoleUser string, userErr error, remoteActive bool, now time.Time) proto.Probe {
	switch {
	case userErr != nil:
		return newProbe(proto.ProbeUnknown, firstLine(userErr.Error(), probeReasonMaxBytes), now)
	case consoleUser != "":
		return newProbe(proto.SessionConsole, "", now)
	case !consoleExists && !remoteActive:
		return newProbe(proto.SessionNone, "the machine has no console session", now)
	case remoteActive:
		return newProbe(proto.SessionRemote, "nobody is logged on to the console session and a remote session is active", now)
	default:
		return newProbe(proto.SessionLogonScreen, "nobody is logged on to the console session", now)
	}
}

type screenScopeInput struct {
	LocalSystem bool
	// RegistrationReason is ScreenCaptureUnavailableReason: why a user-account
	// Agent has no capture helper registered, empty when it has one.
	RegistrationReason string
	// Session is the interactive_session probe value and SessionReason its reason.
	Session       string
	SessionReason string
	ConsoleExists bool
	// HelperReachable is meaningful only for a registered user-account Agent
	// with a logged-on console user. HelperErr is set when the check itself
	// failed in a way that does not mean "no helper there".
	HelperReachable bool
	HelperErr       error
}

// screenScopeProbe says what screen_capture can capture right now.
func screenScopeProbe(in screenScopeInput, now time.Time) proto.Probe {
	if in.Session == proto.ProbeUnknown {
		return newProbe(proto.ProbeUnknown, "interactive session unknown: "+in.SessionReason, now)
	}
	if in.LocalSystem {
		switch in.Session {
		case proto.SessionConsole:
			return newProbe(proto.ScopeNormalAndSecure, "", now)
		case proto.SessionLogonScreen:
			return newProbe(proto.ScopeSecureOnly, "nobody is logged on, so only the logon screen is captured", now)
		case proto.SessionRemote:
			if in.ConsoleExists {
				return newProbe(proto.ScopeSecureOnly, "the console session is at the logon screen", now)
			}
		}
		return newProbe(proto.ScopeNone, "the machine has no console session to capture", now)
	}
	switch {
	case in.RegistrationReason != "":
		return newProbe(proto.ScopeNone, in.RegistrationReason, now)
	case in.Session != proto.SessionConsole:
		return newProbe(proto.ScopeNone, "the interactive session is "+in.Session+", and a user-account Agent captures only a logged-on console desktop", now)
	case in.HelperErr != nil:
		return newProbe(proto.ProbeUnknown, firstLine("capture helper check failed: "+in.HelperErr.Error(), probeReasonMaxBytes), now)
	case !in.HelperReachable:
		return newProbe(proto.ScopeNone, "the capture helper is not running in the console session", now)
	}
	return newProbe(proto.ScopeNormal, "", now)
}
