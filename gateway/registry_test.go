package gateway

import (
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func TestRegistry_RegisterGetUnregister(t *testing.T) {
	reg := NewRegistry()
	conn := &AgentConn{deviceID: "pine"}

	reg.Register(conn)
	got, ok := reg.Get("pine")
	if !ok || got != conn {
		t.Fatalf("Get after Register: ok=%v got=%v", ok, got)
	}

	list := reg.List()
	if len(list) != 1 || list[0].DeviceID != "pine" || !list[0].Connected {
		t.Fatalf("List = %+v", list)
	}

	reg.Unregister(conn)
	if _, ok := reg.Get("pine"); ok {
		t.Fatal("device still registered after Unregister")
	}
}

// TestRegistry_ReconnectRaceDoesNotEvictNewConnection checks that the new
// connection wins on reconnect — it must remain the one the registry
// serves, even once the old connection's readLoop returns (from Register's
// own old.Close(), in the real wsserver flow) and fires its own deferred
// Unregister(old). Registered directly rather than via Register(), which
// would call old.Close() and panic on these bare test AgentConns' nil ws
// field — irrelevant to the identity check this test targets.
func TestRegistry_ReconnectRaceDoesNotEvictNewConnection(t *testing.T) {
	reg := NewRegistry()
	oldConn := &AgentConn{deviceID: "pine"}
	newConn := &AgentConn{deviceID: "pine"}

	reg.conns[oldConn.deviceID] = oldConn
	reg.conns[newConn.deviceID] = newConn // simulates Register(newConn) replacing oldConn

	reg.Unregister(oldConn) // simulates oldConn's readLoop-triggered deferred Unregister

	got, ok := reg.Get("pine")
	if !ok {
		t.Fatal("device evicted entirely by the old connection's teardown")
	}
	if got != newConn {
		t.Fatalf("Get = %v, want the new connection to remain registered", got)
	}
}

func fakeClock(start time.Time) (now func() time.Time, advance func(time.Duration)) {
	cur := start
	return func() time.Time { return cur }, func(d time.Duration) { cur = cur.Add(d) }
}

func TestRegistry_OfflineDeviceStaysListedWithLastSeen(t *testing.T) {
	reg := NewRegistry()
	now, advance := fakeClock(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC))
	reg.now = now
	yes := true
	conn := &AgentConn{
		deviceID: "pine", os: "linux", arch: "amd64", agentVersion: "v1.2.3",
		capabilities: proto.Capabilities{CommandRead: true, Docker: &yes},
	}

	reg.Register(conn)
	connectedAt := now()
	advance(time.Hour)
	reg.Unregister(conn)

	list := reg.List()
	if len(list) != 1 {
		t.Fatalf("List = %+v, want the offline device kept", list)
	}
	got := list[0]
	if got.Connected {
		t.Fatalf("Connected = true after Unregister: %+v", got)
	}
	if !got.LastSeenAt.Equal(connectedAt.Add(time.Hour)) {
		t.Fatalf("LastSeenAt = %v, want the disconnect time %v", got.LastSeenAt, connectedAt.Add(time.Hour))
	}
	if got.OS != "linux" || got.Arch != "amd64" || got.AgentVersion != "v1.2.3" || !got.Capabilities.CommandRead || got.Capabilities.Docker == nil || !*got.Capabilities.Docker {
		t.Fatalf("offline entry lost the last hello data: %+v", got)
	}
}

func TestRegistry_ReconnectMarksConnectedAndReplacesHelloData(t *testing.T) {
	reg := NewRegistry()
	now, advance := fakeClock(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC))
	reg.now = now

	first := &AgentConn{deviceID: "pine", os: "linux", arch: "amd64", agentVersion: "v1.0.0"}
	reg.Register(first)
	reg.Unregister(first)
	advance(time.Hour)

	second := &AgentConn{deviceID: "pine", os: "windows", arch: "arm64", agentVersion: "v2.0.0", capabilities: proto.Capabilities{CommandExec: true}}
	reg.Register(second)

	list := reg.List()
	if len(list) != 1 {
		t.Fatalf("List = %+v, want one entry per device_id", list)
	}
	got := list[0]
	if !got.Connected || got.OS != "windows" || got.Arch != "arm64" || got.AgentVersion != "v2.0.0" || !got.Capabilities.CommandExec {
		t.Fatalf("reconnected entry = %+v", got)
	}
}

func TestRegistry_ReplacedConnectionsLateUnregisterKeepsDeviceConnected(t *testing.T) {
	reg := NewRegistry()
	now, advance := fakeClock(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC))
	reg.now = now

	oldConn := &AgentConn{deviceID: "pine"}
	newConn := &AgentConn{deviceID: "pine", agentVersion: "v2.0.0"}
	reg.Register(oldConn)
	reg.conns["pine"] = newConn // bare AgentConns cannot go through Register's old.Close()
	reg.known["pine"].AgentVersion = "v2.0.0"
	before := reg.known["pine"].LastSeenAt
	advance(time.Hour)

	reg.Unregister(oldConn)

	got := reg.List()[0]
	if !got.Connected {
		t.Fatalf("device shown offline after the old connection's teardown: %+v", got)
	}
	if !got.LastSeenAt.Equal(before) {
		t.Fatalf("LastSeenAt changed to %v by a stale Unregister, want %v", got.LastSeenAt, before)
	}
}

func TestRegistry_ListIsSortedByDeviceID(t *testing.T) {
	reg := NewRegistry()
	for _, id := range []string{"charlie", "alpha", "bravo"} {
		reg.Register(&AgentConn{deviceID: id})
	}

	var ids []string
	for _, d := range reg.List() {
		ids = append(ids, d.DeviceID)
	}
	if len(ids) != 3 || ids[0] != "alpha" || ids[1] != "bravo" || ids[2] != "charlie" {
		t.Fatalf("ids = %v, want [alpha bravo charlie]", ids)
	}
}
