package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// fakeGateway serves one session: it records the hello and the deregister
// frame, then runs reply with the connection.
func fakeGateway(t *testing.T, reply func(ctx context.Context, ws *websocket.Conn)) (url string, frames chan []byte) {
	t.Helper()
	frames = make(chan []byte, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for i := 0; i < 2; i++ {
			_, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			frames <- data
		}
		reply(r.Context(), ws)
	}))
	t.Cleanup(srv.Close)
	return "ws" + srv.URL[len("http"):], frames
}

func deregisterCfg(url string) Config {
	return Config{DeviceID: "pc1", DeviceSecret: "s3cret", GatewayURL: url, AgentVersion: "v1"}
}

func TestDeregister_SendsHelloThenFrameAndReturnsOnAck(t *testing.T) {
	url, frames := fakeGateway(t, func(ctx context.Context, ws *websocket.Conn) {
		ack, _ := json.Marshal(proto.DeregisterAckMessage{Type: proto.TypeDeregisterAck})
		ws.Write(ctx, websocket.MessageText, ack)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := Deregister(ctx, deregisterCfg(url)); err != nil {
		t.Fatal(err)
	}
	var hello proto.Hello
	if err := json.Unmarshal(<-frames, &hello); err != nil {
		t.Fatal(err)
	}
	if hello.Type != proto.TypeHello || hello.DeviceID != "pc1" || hello.DeviceSecret != "s3cret" {
		t.Errorf("hello = %+v", hello)
	}
	if got, want := string(<-frames), `{"type":"deregister","device_id":"pc1"}`; got != want {
		t.Errorf("frame = %s, want %s", got, want)
	}
}

func TestDeregister_FailsWithoutAck(t *testing.T) {
	cases := map[string]func(ctx context.Context, ws *websocket.Conn){
		"closed without a reply": func(ctx context.Context, ws *websocket.Conn) {
			ws.Close(websocket.StatusPolicyViolation, "deregister rejected")
		},
		"another frame": func(ctx context.Context, ws *websocket.Conn) {
			ws.Write(ctx, websocket.MessageText, []byte(`{"type":"request"}`))
		},
		"silence": func(ctx context.Context, ws *websocket.Conn) { <-ctx.Done() },
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			url, _ := fakeGateway(t, reply)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			start := time.Now()
			if err := Deregister(ctx, deregisterCfg(url)); err == nil {
				t.Fatal("want an error")
			}
			if time.Since(start) > 2*time.Second {
				t.Fatalf("returned after %v, want it bound by the context", time.Since(start))
			}
		})
	}
}

func TestDeregister_UnreachableGatewayFailsAndDoesNotLeakSecret(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := "ws" + srv.URL[len("http"):]
	srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Deregister(ctx, deregisterCfg(url))
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("error leaks the secret: %v", err)
	}
}
