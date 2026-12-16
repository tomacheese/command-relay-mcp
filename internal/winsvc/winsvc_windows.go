package winsvc

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Name is the service name the Agent installs itself under.
const Name = "command-relay-agent"

// ElevatedInputName is the service name of the optional elevated input
// component.
const ElevatedInputName = "command-relay-elevated-input"

// StateName returns the lowercase name of an SCM service state.
func StateName(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	default:
		return fmt.Sprintf("unknown (%d)", state)
	}
}

// serviceHandle is the part of *mgr.Service that Stop and WaitForState use,
// so their polling logic can be tested without a real service.
type serviceHandle interface {
	Query() (svc.Status, error)
	Control(c svc.Cmd) (svc.Status, error)
}

const pollInterval = 250 * time.Millisecond

var errPollTimeout = errors.New("poll timeout")

// pollState queries h until done accepts its state or deadline has passed. It
// always queries at least once and returns the last state seen, with
// errPollTimeout when the deadline passed first.
func pollState(h serviceHandle, name string, done func(svc.State) bool, deadline time.Time) (svc.State, error) {
	for {
		status, err := h.Query()
		if err != nil {
			return 0, fmt.Errorf("query service %s: %w", name, err)
		}
		if done(status.State) {
			return status.State, nil
		}
		if time.Now().After(deadline) {
			return status.State, errPollTimeout
		}
		time.Sleep(pollInterval)
	}
}

func waitStopped(h serviceHandle, name string, timeout time.Duration, deadline time.Time) error {
	state, err := pollState(h, name, func(s svc.State) bool { return s == svc.Stopped }, deadline)
	if errors.Is(err, errPollTimeout) {
		return fmt.Errorf("service %s is %s, want %s after %s", name, StateName(state), StateName(svc.Stopped), timeout)
	}
	return err
}

// WaitForState polls s until it reaches want or timeout elapses.
func WaitForState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	state, err := pollState(s, s.Name, func(got svc.State) bool { return got == want }, time.Now().Add(timeout))
	if errors.Is(err, errPollTimeout) {
		return fmt.Errorf("service %s is %s, want %s after %s", s.Name, StateName(state), StateName(want), timeout)
	}
	return err
}

// Stop asks s to stop and waits for it to reach STOPPED within timeout. A
// service that is already stopped is left alone. A service in START_PENDING
// rejects the stop control, so Stop first waits for it to leave that state.
func Stop(s *mgr.Service, timeout time.Duration) error {
	return stop(s, s.Name, timeout)
}

func stop(h serviceHandle, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	state, err := pollState(h, name, func(s svc.State) bool { return s != svc.StartPending }, deadline)
	if errors.Is(err, errPollTimeout) {
		return fmt.Errorf("service %s is still start pending after %s, cannot stop it", name, timeout)
	}
	if err != nil {
		return err
	}
	if state == svc.Stopped {
		return nil
	}
	if state != svc.StopPending {
		if _, err := h.Control(svc.Stop); err != nil {
			return fmt.Errorf("stop service %s: %w", name, err)
		}
	}
	return waitStopped(h, name, timeout, deadline)
}

// Start starts s and waits for it to reach RUNNING.
func Start(s *mgr.Service, timeout time.Duration) error {
	if err := s.Start(); err != nil {
		return fmt.Errorf("start service %s: %w", s.Name, err)
	}
	return WaitForState(s, svc.Running, timeout)
}
