package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// TestMain shortens the keepalive interval/timeout once, on the main
// test goroutine, before any pingLoop goroutine exists. Every later read
// of these package vars from a spawned pingLoop is then safely ordered
// after this write, avoiding a data race against a per-test set/restore.
func TestMain(m *testing.M) {
	pingInterval = 20 * time.Millisecond
	pingTimeout = 20 * time.Millisecond
	os.Exit(m.Run())
}

// TestConnection_MultiplexesConcurrentRequests covers that multiple
// RPCs must be multiplexed on one connection, so a slow handler in
// flight must not block a fast request sent right after it from being
// answered.
func TestConnection_MultiplexesConcurrentRequests(t *testing.T) {
	fastRespondedFirst := make(chan bool, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx := context.Background()

		if _, _, err := c.Read(ctx); err != nil { // hello
			t.Errorf("read hello: %v", err)
			return
		}

		send := func(id, method string) {
			data, _ := json.Marshal(proto.Request{Type: proto.TypeRequest, RequestID: id, Method: method})
			if err := c.Write(ctx, websocket.MessageText, data); err != nil {
				t.Errorf("write %s: %v", id, err)
			}
		}
		// Dispatch the slow request first, then the fast one right after,
		// without waiting for the slow one's response.
		send("slow-1", "slow")
		send("fast-1", "device.ping")

		var order []string
		for i := 0; i < 2; i++ {
			_, data, err := c.Read(ctx)
			if err != nil {
				t.Errorf("read response %d: %v", i, err)
				return
			}
			var resp proto.Response
			if err := json.Unmarshal(data, &resp); err != nil {
				t.Errorf("unmarshal response: %v", err)
				return
			}
			order = append(order, resp.RequestID)
		}
		fastRespondedFirst <- len(order) == 2 && order[0] == "fast-1"
	}))
	defer srv.Close()

	d := NewDispatcher()
	d.Handle("device.ping", Ping)
	d.Handle("slow", func(ctx context.Context, params json.RawMessage) (any, *proto.RPCError) {
		time.Sleep(300 * time.Millisecond)
		return struct{}{}, nil
	})

	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, d, proto.Capabilities{CommandExec: true})

	ctx, cancel := context.WithCancel(context.Background())
	go conn.Run(ctx)
	defer cancel()

	select {
	case fastFirst := <-fastRespondedFirst:
		if !fastFirst {
			t.Fatal("the fast request's response arrived after the slow one — requests were serialized, not multiplexed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not observe both responses in time")
	}
}

// TestConnection_HelloCarriesReportedCapabilities checks that the
// capabilities handed to NewConnection reach the Gateway in the hello,
// including the optional Docker/tmux and sandbox-reason fields.
func TestConnection_HelloCarriesReportedCapabilities(t *testing.T) {
	helloCh := make(chan proto.Hello, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		_, data, err := c.Read(context.Background())
		if err != nil {
			t.Errorf("read hello: %v", err)
			return
		}
		var hello proto.Hello
		if err := json.Unmarshal(data, &hello); err != nil {
			t.Errorf("unmarshal hello: %v", err)
			return
		}
		helloCh <- hello
	}))
	defer srv.Close()

	yes, no := true, false
	caps := proto.Capabilities{CommandExec: true, Docker: &yes, Tmux: &no, SandboxUnavailableReason: "no sandbox here"}
	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", AgentVersion: "v9.9.9", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, NewDispatcher(), caps)

	ctx, cancel := context.WithCancel(context.Background())
	go conn.Run(ctx)
	defer cancel()

	select {
	case hello := <-helloCh:
		if hello.AgentVersion != "v9.9.9" {
			t.Fatalf("agent_version = %q, want v9.9.9", hello.AgentVersion)
		}
		got := hello.Capabilities
		if got.Docker == nil || !*got.Docker || got.Tmux == nil || *got.Tmux || got.SandboxUnavailableReason != "no sandbox here" {
			t.Fatalf("capabilities = %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not receive a hello in time")
	}
}

// TestConnection_HandshakeAndRoundTrip spins up a minimal fake Gateway
// WS endpoint, then verifies the real agent Connection sends a valid
// hello and answers a request/response round trip.
func TestConnection_HandshakeAndRoundTrip(t *testing.T) {
	roundTripDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx := context.Background()

		_, data, err := c.Read(ctx)
		if err != nil {
			t.Errorf("read hello: %v", err)
			return
		}
		var hello proto.Hello
		if err := json.Unmarshal(data, &hello); err != nil || hello.Type != proto.TypeHello || hello.DeviceID != "pine" {
			t.Errorf("bad hello: %v %+v", err, hello)
			return
		}

		req := proto.Request{Type: proto.TypeRequest, RequestID: "gw-1", Method: "device.ping"}
		reqData, _ := json.Marshal(req)
		if err := c.Write(ctx, websocket.MessageText, reqData); err != nil {
			t.Errorf("write request: %v", err)
			return
		}

		_, respData, err := c.Read(ctx)
		if err != nil {
			t.Errorf("read response: %v", err)
			return
		}
		var resp proto.Response
		if err := json.Unmarshal(respData, &resp); err != nil || resp.RequestID != "gw-1" {
			t.Errorf("bad response: %v %+v", err, resp)
			return
		}
		close(roundTripDone)
	}))
	defer srv.Close()

	d := NewDispatcher()
	d.Handle("device.ping", Ping)

	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, d, proto.Capabilities{CommandExec: true})

	ctx, cancel := context.WithCancel(context.Background())
	go conn.Run(ctx)
	defer cancel()

	select {
	case <-roundTripDone:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake/round trip did not complete")
	}
}

// TestConnection_SendsKeepalivePingsWhileIdle covers that runOnce sends
// periodic WebSocket pings even when no RPC traffic is flowing. Idle
// infra between Agent and Gateway (reverse proxies, Cloudflare, etc.)
// can otherwise silently close the connection.
func TestConnection_SendsKeepalivePingsWhileIdle(t *testing.T) {
	pings := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OnPingReceived: func(ctx context.Context, payload []byte) bool {
				select {
				case pings <- struct{}{}:
				default:
				}
				return true
			},
		})
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			t.Errorf("read hello: %v", err)
			return
		}
		// No further RPC traffic — CloseRead pumps frames in the
		// background so incoming pings are still processed while we
		// otherwise stay idle, mirroring a real idle Gateway connection.
		readCtx := c.CloseRead(context.Background())
		<-readCtx.Done()
	}))
	defer srv.Close()

	d := NewDispatcher()
	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, d, proto.Capabilities{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go conn.Run(ctx)

	received := 0
	timeout := time.After(2 * time.Second)
	for received < 3 {
		select {
		case <-pings:
			received++
		case <-timeout:
			t.Fatalf("received only %d keepalive pings in time, want at least 3", received)
		}
	}
}

// TestConnection_KeepaliveFailureTriggersReconnect covers a keepalive
// ping that never gets a pong: a "blackholed" connection, where ws.Read
// alone would hang forever. This must force a reconnect via runOnce's
// own ping timeout, rather than relying on the transport to notice.
func TestConnection_KeepaliveFailureTriggersReconnect(t *testing.T) {
	var connectCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OnPingReceived: func(ctx context.Context, payload []byte) bool {
				return false // never send a pong — simulate a blackholed connection
			},
		})
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx := context.Background()
		if _, _, err := c.Read(ctx); err != nil { // hello
			t.Errorf("read hello: %v", err)
			return
		}
		connectCount.Add(1)
		readCtx := c.CloseRead(context.Background())
		<-readCtx.Done()
	}))
	defer srv.Close()

	d := NewDispatcher()
	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, d, proto.Capabilities{})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go conn.Run(ctx)

	deadline := time.After(3 * time.Second)
	for {
		if connectCount.Load() >= 2 {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("connectCount = %d after 3s, want >= 2 (a keepalive timeout should have forced a reconnect)", connectCount.Load())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestConnection_LargeResponseDoesNotBreakConnection verifies that a
// WebSocket message larger than coder/websocket's 32KiB default read
// limit does not close the connection, once SetReadLimit is applied
// after Dial.
func TestConnection_LargeResponseDoesNotBreakConnection(t *testing.T) {
	const bigParamsLen = 64 * 1024 // well above the 32,768-byte default
	roundTripDone := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		defer c.CloseNow()
		ctx := context.Background()

		if _, _, err := c.Read(ctx); err != nil { // hello
			t.Errorf("read hello: %v", err)
			return
		}

		req := proto.Request{
			Type: proto.TypeRequest, RequestID: "gw-1", Method: "big",
			Params: json.RawMessage(`"` + strings.Repeat("x", bigParamsLen) + `"`),
		}
		reqData, _ := json.Marshal(req)
		if err := c.Write(ctx, websocket.MessageText, reqData); err != nil {
			t.Errorf("write large request: %v", err)
			return
		}

		_, respData, err := c.Read(ctx)
		if err != nil {
			t.Errorf("read response: %v", err)
			return
		}
		var resp proto.Response
		if err := json.Unmarshal(respData, &resp); err != nil || resp.RequestID != "gw-1" {
			t.Errorf("bad response: %v %+v", err, resp)
			return
		}
		close(roundTripDone)
	}))
	defer srv.Close()

	d := NewDispatcher()
	d.Handle("big", func(ctx context.Context, params json.RawMessage) (any, *proto.RPCError) {
		return struct{}{}, nil
	})

	cfg := Config{DeviceID: "pine", DeviceSecret: "s3cr3t", GatewayURL: "ws" + srv.URL[len("http"):]}
	conn := NewConnection(cfg, d, proto.Capabilities{})

	ctx, cancel := context.WithCancel(context.Background())
	go conn.Run(ctx)
	defer cancel()

	select {
	case <-roundTripDone:
	case <-time.After(3 * time.Second):
		t.Fatal("large request/response round trip did not complete — did the default 32KiB read limit close the connection?")
	}
}
