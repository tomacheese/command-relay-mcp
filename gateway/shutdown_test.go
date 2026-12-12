package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

func serveOn(t *testing.T, h http.Handler) (*http.Server, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	return srv, "http://" + ln.Addr().String()
}

func TestGracefulShutdown_WaitsForInFlightHandlerBeforeClosingAgents(t *testing.T) {
	started := make(chan struct{})
	var handlerDone atomic.Bool
	mcpSrv, url := serveOn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(300 * time.Millisecond)
		handlerDone.Store(true)
		io.WriteString(w, "finished")
	}))

	reg := NewRegistry()
	agentSrv, agentURL := serveOn(t, NewWSServer(reg, func(s string) bool { return s == "s3cr3t" }))

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer dialCancel()
	ws, _, err := websocket.Dial(dialCtx, "ws"+agentURL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer ws.CloseNow()
	hello, _ := json.Marshal(proto.Hello{Type: proto.TypeHello, DeviceID: "pine", DeviceSecret: "s3cr3t", OS: "linux", Arch: "amd64"})
	if err := ws.Write(dialCtx, websocket.MessageText, hello); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := reg.Get("pine"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("device never registered")
		}
	}

	handlerDoneWhenAgentDropped := make(chan bool, 1)
	go func() {
		_, _, _ = ws.Read(context.Background())
		handlerDoneWhenAgentDropped <- handlerDone.Load()
	}()

	type result struct {
		body string
		err  error
	}
	res := make(chan result, 1)
	go func() {
		resp, err := http.Get(url)
		if err != nil {
			res <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		res <- result{body: string(b), err: err}
	}()
	<-started

	GracefulShutdown(5*time.Second, reg, mcpSrv, agentSrv)

	r := <-res
	if r.err != nil || r.body != "finished" {
		t.Fatalf("client got body=%q err=%v, want the normal response", r.body, r.err)
	}
	select {
	case done := <-handlerDoneWhenAgentDropped:
		if !done {
			t.Fatal("the agent was disconnected while an MCP handler was still in flight")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the agent connection was never closed")
	}
}

func TestGracefulShutdown_CutsOffAfterGracePeriod(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	mcpSrv, url := serveOn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
	}))
	agentSrv, _ := serveOn(t, http.NewServeMux())

	errc := make(chan error, 1)
	go func() {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
		}
		errc <- err
	}()
	<-started

	t0 := time.Now()
	GracefulShutdown(200*time.Millisecond, NewRegistry(), mcpSrv, agentSrv)
	if d := time.Since(t0); d < 200*time.Millisecond || d > 3*time.Second {
		t.Fatalf("GracefulShutdown took %s, want about the 200ms grace period", d)
	}
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("client succeeded, want a transport error after the cut-off")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("client was not cut off")
	}
}
