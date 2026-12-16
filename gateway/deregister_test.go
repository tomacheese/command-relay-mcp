package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// dialSession opens an authenticated Agent session without the request
// serving loop of testDialedDevice, so the test reads the Gateway's frames
// itself.
func dialSession(t *testing.T, httpURL, deviceID string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+httpURL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	data, _ := json.Marshal(proto.Hello{Type: proto.TypeHello, DeviceID: deviceID, OS: "linux", Arch: "amd64"})
	if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	return ws
}

func sendDeregister(t *testing.T, ws *websocket.Conn, deviceID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	data, _ := json.Marshal(proto.DeregisterMessage{Type: proto.TypeDeregister, DeviceID: deviceID})
	if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write deregister: %v", err)
	}
}

// nextFrameType returns the type of the next frame, or "" with the read error.
func nextFrameType(ws *websocket.Conn) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := ws.Read(ctx)
	if err != nil {
		return "", err
	}
	var f struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return "", err
	}
	return f.Type, nil
}

// registryFilePath returns a registry file path in a directory that is removed
// at cleanup. Session handlers persist the registry asynchronously, so a write
// can still be in flight when the test body ends; the removal retries.
func registryFilePath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "deregister-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 100; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("could not remove %s", dir)
	})
	return filepath.Join(dir, "devices.json")
}

func knownIDs(reg *Registry) []string {
	var ids []string
	for _, d := range reg.List() {
		ids = append(ids, d.DeviceID)
	}
	return ids
}

func persistedIDs(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f registryFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range f.Devices {
		ids = append(ids, d.DeviceID)
	}
	return ids
}

func waitForKnown(t *testing.T, reg *Registry, want ...string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := knownIDs(reg)
		if equalStrings(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("known devices = %v, want %v", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDeregister_RemovesDeviceFromRegistryAndFileAndAcks(t *testing.T) {
	path := registryFilePath(t)
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := newFakeAgentServer(t, reg)
	defer srv.Close()
	other := dialSession(t, srv.URL, "other")
	gone := dialSession(t, srv.URL, "gone")
	waitForKnown(t, reg, "gone", "other")

	sendDeregister(t, gone, "gone")
	if typ, err := nextFrameType(gone); err != nil || typ != proto.TypeDeregisterAck {
		t.Fatalf("frame = %q, %v; want %q", typ, err, proto.TypeDeregisterAck)
	}
	waitForKnown(t, reg, "other")
	if _, ok := reg.Get("gone"); ok {
		t.Fatal("deregistered device still has a live connection")
	}
	if got := persistedIDs(t, path); !equalStrings(got, []string{"other"}) {
		t.Fatalf("persisted devices = %v, want [other]", got)
	}
	if _, ok := reg.Get("other"); !ok {
		t.Fatal("an unrelated device lost its connection")
	}
	_ = other
}

func TestDeregister_MismatchedDeviceIDChangesNothingAndClosesSession(t *testing.T) {
	path := registryFilePath(t)
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := newFakeAgentServer(t, reg)
	defer srv.Close()
	dialSession(t, srv.URL, "victim")
	attacker := dialSession(t, srv.URL, "attacker")
	waitForKnown(t, reg, "attacker", "victim")

	sendDeregister(t, attacker, "victim")
	if typ, err := nextFrameType(attacker); err == nil {
		t.Fatalf("got frame %q, want the session closed without an ack", typ)
	}
	waitForDevice(t, reg, "attacker", false)
	waitForKnown(t, reg, "attacker", "victim")
	if _, ok := reg.Get("victim"); !ok {
		t.Fatal("the named device lost its live connection")
	}
	if got := persistedIDs(t, path); !equalStrings(got, []string{"attacker", "victim"}) {
		t.Fatalf("persisted devices = %v, want [attacker victim]", got)
	}
}

func TestRegistry_DeregisterIgnoresSupersededConnection(t *testing.T) {
	reg := NewRegistry()
	oldConn := &AgentConn{deviceID: "pine"}
	newConn := &AgentConn{deviceID: "pine"}
	reg.Register(oldConn)
	// Registered directly: Register would call oldConn.Close() on a nil ws.
	reg.conns["pine"] = newConn

	if reg.Deregister(oldConn, "pine") {
		t.Fatal("a superseded connection deregistered the device")
	}
	if got := knownIDs(reg); !equalStrings(got, []string{"pine"}) {
		t.Fatalf("known devices = %v, want [pine]", got)
	}
	if !reg.Deregister(newConn, "pine") {
		t.Fatal("the registered connection was refused")
	}
	if got := knownIDs(reg); len(got) != 0 {
		t.Fatalf("known devices = %v, want none", got)
	}
}

func TestDeregister_DeviceRegistersAgainOnFreshConnection(t *testing.T) {
	reg := NewRegistry()
	srv := newFakeAgentServer(t, reg)
	defer srv.Close()
	first := dialSession(t, srv.URL, "pine")
	waitForKnown(t, reg, "pine")
	sendDeregister(t, first, "pine")
	if typ, err := nextFrameType(first); err != nil || typ != proto.TypeDeregisterAck {
		t.Fatalf("frame = %q, %v", typ, err)
	}
	waitForKnown(t, reg)

	dialSession(t, srv.URL, "pine")
	waitForKnown(t, reg, "pine")
	waitForDevice(t, reg, "pine", true)
}
