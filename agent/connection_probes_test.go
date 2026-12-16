package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

type stubProbeSource struct {
	probes  proto.Probes
	changes chan struct{}
}

func newStubProbeSource(p proto.Probes) *stubProbeSource {
	return &stubProbeSource{probes: p, changes: make(chan struct{}, 1)}
}

func (s *stubProbeSource) Snapshot() proto.Probes   { return s.probes }
func (s *stubProbeSource) Changes() <-chan struct{} { return s.changes }

func (g *updateGateway) startAgentWithProbes(t *testing.T, src ProbeSource) {
	t.Helper()
	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + g.srv.URL[len("http"):]}
	conn := NewConnection(cfg, NewDispatcher(), proto.Capabilities{})
	if src != nil {
		conn.WithProbeSource(src)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.Run(ctx)
}

func TestConnection_HelloOmitsProbesWithoutSourceOrWithEmptySnapshot(t *testing.T) {
	for name, src := range map[string]ProbeSource{"no source": nil, "empty snapshot": newStubProbeSource(proto.Probes{})} {
		g := newUpdateGateway(t, false)
		g.startAgentWithProbes(t, src)
		if hello := recv(t, g.hellos, "hello", 3*time.Second); strings.Contains(hello, `"probes"`) {
			t.Errorf("%s: hello = %s, want no probes key", name, hello)
		}
	}
}

func TestConnection_HelloCarriesProbes(t *testing.T) {
	g := newUpdateGateway(t, false)
	g.startAgentWithProbes(t, newStubProbeSource(proto.Probes{Sudo: &proto.Probe{Value: proto.SudoUnavailable, Reason: "a password is required", MeasuredAt: "2026-12-16T01:02:03Z"}}))

	hello := recv(t, g.hellos, "hello", 3*time.Second)
	const want = `"probes":{"sudo":{"value":"unavailable","reason":"a password is required","measured_at":"2026-12-16T01:02:03Z"}}`
	if !strings.Contains(hello, want) {
		t.Fatalf("hello = %s, want it to contain %s", hello, want)
	}
}

func TestConnection_PushesProbeStatusOnChange(t *testing.T) {
	g := newUpdateGateway(t, false)
	src := newStubProbeSource(proto.Probes{Sudo: &proto.Probe{Value: proto.SudoUnavailable, MeasuredAt: "2026-12-16T01:00:00Z"}})
	g.startAgentWithProbes(t, src)
	recv(t, g.hellos, "hello", 3*time.Second)

	next := proto.Probes{Sudo: &proto.Probe{Value: proto.SudoAvailable, MeasuredAt: "2026-12-16T01:05:00Z"}}
	src.probes = next
	src.changes <- struct{}{}

	frame := recv(t, g.frames, "probe_status frame", 3*time.Second)
	var msg proto.ProbeStatusMessage
	if err := json.Unmarshal([]byte(frame), &msg); err != nil {
		t.Fatalf("unmarshal %s: %v", frame, err)
	}
	if msg.Type != proto.TypeProbeStatus || msg.Probes.Sudo == nil || *msg.Probes.Sudo != *next.Sudo {
		t.Fatalf("frame = %+v, want probe_status carrying %+v", msg, *next.Sudo)
	}
}
