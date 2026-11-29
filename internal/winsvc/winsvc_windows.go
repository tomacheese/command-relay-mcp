package winsvc

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Name is the service name the Agent installs itself under.
const Name = "command-relay-agent"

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

// WaitForState polls s until it reaches want or timeout elapses.
func WaitForState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		status, err := s.Query()
		if err != nil {
			return fmt.Errorf("query service %s: %w", s.Name, err)
		}
		if status.State == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("service %s is %s, want %s after %s", s.Name, StateName(status.State), StateName(want), timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// Stop asks s to stop and waits for it to reach STOPPED. A service that is
// already stopped is left alone.
func Stop(s *mgr.Service, timeout time.Duration) error {
	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("query service %s: %w", s.Name, err)
	}
	if status.State == svc.Stopped {
		return nil
	}
	if status.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil {
			return fmt.Errorf("stop service %s: %w", s.Name, err)
		}
	}
	return WaitForState(s, svc.Stopped, timeout)
}

// Start starts s and waits for it to reach RUNNING.
func Start(s *mgr.Service, timeout time.Duration) error {
	if err := s.Start(); err != nil {
		return fmt.Errorf("start service %s: %w", s.Name, err)
	}
	return WaitForState(s, svc.Running, timeout)
}
