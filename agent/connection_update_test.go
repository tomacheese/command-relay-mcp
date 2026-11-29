package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// updateGateway is a fake Gateway that records every hello and every later
// frame the Agent sends. dropFirst closes the first connection right after
// its hello.
type updateGateway struct {
	hellos    chan string
	frames    chan string
	dropFirst bool
	conns     atomic.Int32
	srv       *httptest.Server
}

func newUpdateGateway(t *testing.T, dropFirst bool) *updateGateway {
	t.Helper()
	g := &updateGateway{hellos: make(chan string, 10), frames: make(chan string, 10), dropFirst: dropFirst}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		n := g.conns.Add(1)
		_, data, err := c.Read(context.Background())
		if err != nil {
			return
		}
		g.hellos <- string(data)
		if g.dropFirst && n == 1 {
			return
		}
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			g.frames <- string(data)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *updateGateway) startAgent(t *testing.T, src UpdateSource) {
	t.Helper()
	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + g.srv.URL[len("http"):]}
	conn := NewConnection(cfg, NewDispatcher(), proto.Capabilities{})
	if src != nil {
		conn.WithUpdateSource(src)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.Run(ctx)
}

func recv(t *testing.T, ch <-chan string, what string, timeout time.Duration) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", what)
		return ""
	}
}

func TestConnection_HelloOmitsUpdateWithoutSource(t *testing.T) {
	g := newUpdateGateway(t, false)
	g.startAgent(t, nil)

	hello := recv(t, g.hellos, "hello", 3*time.Second)
	if strings.Contains(hello, `"update"`) {
		t.Fatalf("hello = %s, want no update key", hello)
	}
}

func TestConnection_HelloCarriesUpdateStatus(t *testing.T) {
	g := newUpdateGateway(t, false)
	g.startAgent(t, newStubUpdateController(proto.UpdateStatus{State: proto.UpdateStateFailed, LastError: "boom"}))

	hello := recv(t, g.hellos, "hello", 3*time.Second)
	const want = `"update":{"state":"failed","last_error":"boom"}`
	if !strings.Contains(hello, want) {
		t.Fatalf("hello = %s, want it to contain %s", hello, want)
	}
}

func TestConnection_PushesUpdateStatusOnChange(t *testing.T) {
	g := newUpdateGateway(t, false)
	src := newStubUpdateController(proto.UpdateStatus{State: proto.UpdateStateUnknown})
	g.startAgent(t, src)
	recv(t, g.hellos, "hello", 3*time.Second)

	src.set(proto.UpdateStatus{State: proto.UpdateStateUpToDate, LatestVersion: "1.2.3", LastCheckedAt: "2026-11-30T01:02:03Z"})

	frame := recv(t, g.frames, "update_status frame", 3*time.Second)
	var msg proto.UpdateStatusMessage
	if err := json.Unmarshal([]byte(frame), &msg); err != nil {
		t.Fatalf("unmarshal %s: %v", frame, err)
	}
	want := proto.UpdateStatusMessage{Type: proto.TypeUpdateStatus, Update: proto.UpdateStatus{State: proto.UpdateStateUpToDate, LatestVersion: "1.2.3", LastCheckedAt: "2026-11-30T01:02:03Z"}}
	if msg != want {
		t.Fatalf("frame = %+v, want %+v", msg, want)
	}
}

// TestConnection_ReconnectHelloCarriesLatestStatus covers a status change
// that happens while no connection is up: the next hello must report it.
func TestConnection_ReconnectHelloCarriesLatestStatus(t *testing.T) {
	g := newUpdateGateway(t, true)
	src := newStubUpdateController(proto.UpdateStatus{State: proto.UpdateStateUnknown})
	g.startAgent(t, src)

	first := recv(t, g.hellos, "first hello", 3*time.Second)
	if !strings.Contains(first, `"update":{"state":"unknown"}`) {
		t.Fatalf("first hello = %s, want state unknown", first)
	}
	src.set(proto.UpdateStatus{State: proto.UpdateStatePending, LatestVersion: "2.0.0"})

	second := recv(t, g.hellos, "second hello", 6*time.Second)
	const want = `"update":{"state":"pending","latest_version":"2.0.0"}`
	if !strings.Contains(second, want) {
		t.Fatalf("second hello = %s, want it to contain %s", second, want)
	}
}
