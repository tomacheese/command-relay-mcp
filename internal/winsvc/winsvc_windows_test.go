package winsvc

import (
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/windows/svc"
)

// fakeHandle replays states one per Query (the last one repeats) and records
// the state seen by each stop control.
type fakeHandle struct {
	states     []svc.State
	queries    int
	controls   int
	stateAtCtl svc.State
	controlErr error
}

func (f *fakeHandle) Query() (svc.Status, error) {
	i := f.queries
	if i >= len(f.states) {
		i = len(f.states) - 1
	}
	f.queries++
	return svc.Status{State: f.states[i]}, nil
}

func (f *fakeHandle) Control(svc.Cmd) (svc.Status, error) {
	f.controls++
	i := f.queries - 1
	f.stateAtCtl = f.states[min(i, len(f.states)-1)]
	return svc.Status{}, f.controlErr
}

func TestStop_WaitsForStartPendingToEndBeforeControl(t *testing.T) {
	h := &fakeHandle{states: []svc.State{svc.StartPending, svc.StartPending, svc.Running, svc.Stopped}}
	if err := stop(h, "x", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if h.controls != 1 || h.stateAtCtl != svc.Running {
		t.Fatalf("controls = %d at state %s, want one control at running", h.controls, StateName(h.stateAtCtl))
	}
}

func TestStop_StartPendingForeverSendsNoControl(t *testing.T) {
	h := &fakeHandle{states: []svc.State{svc.StartPending}}
	err := stop(h, "command-relay-agent", 300*time.Millisecond)
	want := "service command-relay-agent is still start pending after 300ms, cannot stop it"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if h.controls != 0 {
		t.Fatalf("controls = %d, want none", h.controls)
	}
}

func TestStop_StoppedAndStopPendingSendNoControl(t *testing.T) {
	stopped := &fakeHandle{states: []svc.State{svc.Stopped}}
	if err := stop(stopped, "x", time.Second); err != nil || stopped.controls != 0 {
		t.Fatalf("stopped: err = %v, controls = %d", err, stopped.controls)
	}
	pending := &fakeHandle{states: []svc.State{svc.StopPending, svc.Stopped}}
	if err := stop(pending, "x", 5*time.Second); err != nil || pending.controls != 0 {
		t.Fatalf("stop pending: err = %v, controls = %d", err, pending.controls)
	}
}

func TestStop_RunningSendsOneControl(t *testing.T) {
	h := &fakeHandle{states: []svc.State{svc.Running, svc.StopPending, svc.Stopped}}
	if err := stop(h, "x", 5*time.Second); err != nil || h.controls != 1 {
		t.Fatalf("err = %v, controls = %d, want one control", err, h.controls)
	}
}

func TestStop_ControlErrorIsReported(t *testing.T) {
	h := &fakeHandle{states: []svc.State{svc.Running}, controlErr: errors.New("denied")}
	err := stop(h, "x", time.Second)
	if err == nil || err.Error() != "stop service x: denied" {
		t.Fatalf("error = %v", err)
	}
}

func TestStop_NeverReachingStoppedReportsState(t *testing.T) {
	h := &fakeHandle{states: []svc.State{svc.Running, svc.StopPending}}
	err := stop(h, "x", 300*time.Millisecond)
	want := "service x is stop pending, want stopped after 300ms"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
