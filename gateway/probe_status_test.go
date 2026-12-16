package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func probesOf(t *testing.T, reg *Registry, deviceID string) *proto.Probes {
	t.Helper()
	for _, d := range reg.List() {
		if d.DeviceID == deviceID {
			return d.Probes
		}
	}
	t.Fatalf("device %q not listed", deviceID)
	return nil
}

func waitForProbes(t *testing.T, reg *Registry, deviceID string, want proto.Probes) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		for _, d := range reg.List() {
			if d.DeviceID == deviceID && d.Probes != nil && reflect.DeepEqual(*d.Probes, want) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("probes of %q = %+v, want %+v", deviceID, probesOf(t, reg, deviceID), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sendProbeStatus(t *testing.T, ws *websocket.Conn, p proto.Probes) {
	t.Helper()
	data, err := json.Marshal(proto.ProbeStatusMessage{Type: proto.TypeProbeStatus, Probes: p})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write probe_status: %v", err)
	}
}

func sudoProbe(value, at string) *proto.Probe {
	return &proto.Probe{Value: value, MeasuredAt: at}
}

func TestDevicesList_ProbesOmittedForAgentThatReportsNone(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "old-agent", OS: "linux", Arch: "amd64"})

	caps := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)
	if _, present := caps["probes"]; present {
		t.Fatalf("capabilities = %#v, want no probes key", caps)
	}
}

func TestDevicesList_ShowsHelloProbesThenPushedProbes(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	hello := proto.Probes{Sudo: &proto.Probe{Value: proto.SudoUnavailable, Reason: "a password is required", MeasuredAt: "2026-12-16T01:00:00Z"}}
	d := newTestDialedDeviceWithHello(t, wsSrv.URL, proto.Hello{
		Type: proto.TypeHello, DeviceID: "nuts", OS: "linux", Arch: "amd64", Probes: &hello,
	})
	defer d.Close()

	waitForProbes(t, reg, "nuts", hello)
	want := map[string]any{"sudo": map[string]any{"value": "unavailable", "reason": "a password is required", "measured_at": "2026-12-16T01:00:00Z"}}
	if got := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)["probes"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("probes after hello = %#v, want %#v", got, want)
	}

	pushed := proto.Probes{Sudo: sudoProbe(proto.SudoAvailable, "2026-12-16T01:05:00Z")}
	sendProbeStatus(t, d.ws, pushed)
	waitForProbes(t, reg, "nuts", pushed)
	want = map[string]any{"sudo": map[string]any{"value": "available", "measured_at": "2026-12-16T01:05:00Z"}}
	if got := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)["probes"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("probes after push = %#v, want %#v", got, want)
	}
}

func TestWSServer_SanitizesPushedProbes(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	waitForDevice(t, reg, "pine", true)

	sendProbeStatus(t, d.ws, proto.Probes{
		Sudo:               &proto.Probe{Value: "maybe", Reason: strings.Repeat("r", 600), MeasuredAt: "yesterday"},
		InteractiveSession: &proto.Probe{Value: proto.SessionConsole, MeasuredAt: "2026-12-16T10:00:00+09:00"},
	})
	waitForProbes(t, reg, "pine", proto.Probes{
		Sudo:               &proto.Probe{Value: proto.ProbeUnknown, Reason: strings.Repeat("r", 512)},
		InteractiveSession: &proto.Probe{Value: proto.SessionConsole, MeasuredAt: "2026-12-16T01:00:00Z"},
	})
}

func TestRegistry_SetProbesIgnoresSupersededConnection(t *testing.T) {
	reg := NewRegistry()
	oldConn := &AgentConn{deviceID: "pine"}
	newConn := &AgentConn{deviceID: "pine"}
	reg.Register(oldConn)
	// Registered directly: Register would call oldConn.Close() on a nil ws.
	reg.conns["pine"] = newConn

	reg.SetProbes(oldConn, proto.Probes{Sudo: sudoProbe(proto.SudoAvailable, "2026-12-16T01:00:00Z")})
	if got := probesOf(t, reg, "pine"); got != nil {
		t.Fatalf("probes = %+v, want the superseded connection's frame ignored", got)
	}

	want := proto.Probes{Sudo: sudoProbe(proto.SudoUnavailable, "2026-12-16T01:01:00Z")}
	reg.SetProbes(newConn, want)
	if got := probesOf(t, reg, "pine"); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("probes = %+v, want %+v", got, want)
	}

	reg.SetProbes(newConn, proto.Probes{})
	if got := probesOf(t, reg, "pine"); got != nil {
		t.Fatalf("probes = %+v, want cleared by an empty frame", got)
	}
}

func TestRegistry_OfflineDeviceKeepsLastProbesAndReconnectReplacesThem(t *testing.T) {
	reg := NewRegistry()
	first := &AgentConn{deviceID: "pine", probes: &proto.Probes{Sudo: sudoProbe(proto.SudoAvailable, "2026-12-16T01:00:00Z")}}
	reg.Register(first)
	reg.Unregister(first)
	if got := probesOf(t, reg, "pine"); got == nil || got.Sudo == nil || got.Sudo.Value != proto.SudoAvailable {
		t.Fatalf("offline probes = %+v, want the last reported", got)
	}

	reg.Register(&AgentConn{deviceID: "pine"})
	if got := probesOf(t, reg, "pine"); got != nil {
		t.Fatalf("probes = %+v, want nil after a reconnect from an Agent that reports none", got)
	}
}

func TestPersistentRegistry_ProbesSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	conn := &AgentConn{deviceID: "pine", os: "linux", arch: "amd64"}
	reg.Register(conn)
	want := proto.Probes{Sudo: &proto.Probe{Value: proto.SudoUnavailable, Reason: "a password is required", MeasuredAt: "2026-12-16T01:00:00Z"}}
	reg.SetProbes(conn, want)
	reg.Unregister(conn)

	second, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := probesOf(t, second, "pine"); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("reloaded probes = %+v, want %+v", got, want)
	}
}

func TestPersistentRegistry_LoadSanitizesHandEditedProbesAndAcceptsOldFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	edited := `{"devices":[` +
		`{"device_id":"old","os":"linux","arch":"amd64","agent_version":"1","capabilities":{"command_read":false,"command_exec":true,"process":true,"filesystem":true},"last_seen_at":"2026-11-30T00:00:00Z"},` +
		`{"device_id":"edited","os":"linux","arch":"amd64","agent_version":"1","capabilities":{"command_read":false,"command_exec":true,"process":true,"filesystem":true},"probes":{"sudo":{"value":"yes","measured_at":"later"}},"last_seen_at":"2026-11-30T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatalf("seed registry: %v", err)
	}
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	if got := probesOf(t, reg, "old"); got != nil {
		t.Fatalf("old file probes = %+v, want nil", got)
	}
	want := proto.Probes{Sudo: &proto.Probe{Value: proto.ProbeUnknown, Reason: `unrecognized value "yes"`}}
	if got := probesOf(t, reg, "edited"); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("edited probes = %+v, want %+v", got, want)
	}
}

func TestDevicesList_DoesNotCallTheAgent(t *testing.T) {
	e := newBatchEnv(t)
	d := e.addDevice("pine", echoReply)
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "devices_list"})
	if err != nil || res.IsError {
		t.Fatalf("devices_list: err=%v res=%+v", err, res)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.calls) != 0 {
		t.Fatalf("Agent received requests %v from devices_list, want none", d.calls)
	}
}

func TestWSServer_StoresPushedElevatedInputProbe(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	waitForDevice(t, reg, "pine", true)

	sendProbeStatus(t, d.ws, proto.Probes{ElevatedInput: &proto.Probe{Value: proto.ElevatedInputUnavailable, Reason: "not installed", MeasuredAt: "2026-12-16T10:00:00+09:00"}})
	waitForProbes(t, reg, "pine", proto.Probes{ElevatedInput: &proto.Probe{Value: proto.ElevatedInputUnavailable, Reason: "not installed", MeasuredAt: "2026-12-16T01:00:00Z"}})
	want := map[string]any{"elevated_input": map[string]any{"value": "unavailable", "reason": "not installed", "measured_at": "2026-12-16T01:00:00Z"}}
	if got := rawDevicesList(t, reg)[0]["capabilities"].(map[string]any)["probes"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("probes = %#v, want %#v", got, want)
	}
}
