package agent

import (
	"context"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

type stubSource struct{ changes chan struct{} }

func (s stubSource) Status() proto.UpdateStatus {
	return proto.UpdateStatus{State: proto.UpdateStatePending}
}
func (s stubSource) Snapshot() proto.Probes {
	return proto.Probes{Sudo: &proto.Probe{Value: proto.SudoAvailable}}
}
func (s stubSource) Changes() <-chan struct{} { return s.changes }

func waitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("no signal")
	}
}

// The second subscriber is not drained while signals arrive, like a
// disconnected Connection.
func TestFanOutUpdates_IdleSubscriberDoesNotDelayOthers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := stubSource{changes: make(chan struct{})}
	out := FanOutUpdates(ctx, src, 2)
	for range 3 {
		src.changes <- struct{}{}
		waitSignal(t, out[0].Changes())
	}
	waitSignal(t, out[1].Changes())
	if out[0].Status().State != proto.UpdateStatePending {
		t.Fatal("Status is not delegated")
	}
}

func TestFanOutProbes_EverySubscriberIsSignaled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := stubSource{changes: make(chan struct{})}
	out := FanOutProbes(ctx, src, 2)
	src.changes <- struct{}{}
	for _, o := range out {
		waitSignal(t, o.Changes())
		if o.Snapshot().Sudo == nil {
			t.Fatal("Snapshot is not delegated")
		}
	}
}
