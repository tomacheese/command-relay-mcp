package agent

import (
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// pingInterval is how often runOnce pings the Gateway while otherwise
// idle. Infra between Agent and Gateway (reverse proxies, Cloudflare,
// etc.) can silently close an idle connection without this.
// Overridden by tests to a much shorter interval.
var pingInterval = 30 * time.Second

// pingTimeout bounds how long a single keepalive ping waits for its pong
// before being treated as a failed connection. Overridden by tests.
var pingTimeout = 10 * time.Second

type Connection struct {
	cfg          Config
	dispatcher   *Dispatcher
	capabilities proto.Capabilities
	// updates is optional: without it the Agent reports no update status.
	updates UpdateSource
	// probes is optional: without it the Agent reports no measured probes.
	probes ProbeSource
	// wg tracks every in-flight per-request handler goroutine across
	// reconnects. It is owned by Connection, not scoped to a single
	// runOnce call, so a slow handler left over from a dead connection
	// can never block the reconnect loop from dialing a new one — only
	// Run()'s own shutdown path waits for it.
	wg sync.WaitGroup
}

func NewConnection(cfg Config, d *Dispatcher, caps proto.Capabilities) *Connection {
	return &Connection{cfg: cfg, dispatcher: d, capabilities: caps}
}

// WithUpdateSource makes the Connection report src's auto-update status in
// every hello and push it to the Gateway after each change. Call it before Run.
func (c *Connection) WithUpdateSource(src UpdateSource) *Connection {
	c.updates = src
	return c
}

// WithProbeSource makes the Connection report src's measured probes in every
// hello and push them to the Gateway after each measurement. Call it before Run.
func (c *Connection) WithProbeSource(src ProbeSource) *Connection {
	c.probes = src
	return c
}

// Run connects, handshakes, serves requests until the connection drops,
// then reconnects with exponential backoff and jitter until ctx is
// cancelled. It waits for every in-flight per-request handler goroutine
// to finish before returning, so the caller can safely terminate
// managed processes only once handling has fully drained.
func (c *Connection) Run(ctx context.Context) error {
	defer c.wg.Wait()
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := c.runOnce(ctx); err != nil {
			log.Printf("agent: connection to %s lost: %v (retrying in %s)", c.cfg.RedactedGatewayURL(), err, backoff)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff + time.Duration(rand.Int63n(int64(backoff)/2+1))):
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (c *Connection) runOnce(ctx context.Context) error {
	ws, _, err := websocket.Dial(ctx, c.cfg.GatewayURL, nil)
	if err != nil {
		return c.cfg.redactGatewayErr(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(proto.MaxRPCMessageBytes)

	hello := proto.Hello{
		Type: proto.TypeHello, DeviceID: c.cfg.DeviceID, DeviceSecret: c.cfg.DeviceSecret,
		AgentVersion: c.cfg.AgentVersion, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Capabilities: c.capabilities,
	}
	if c.updates != nil {
		status := c.updates.Status()
		hello.Update = &status
	}
	if c.probes != nil {
		if snapshot := c.probes.Snapshot(); !snapshot.IsEmpty() {
			hello.Probes = &snapshot
		}
	}
	helloData, err := json.Marshal(hello)
	if err != nil {
		return err
	}
	if err := ws.Write(ctx, websocket.MessageText, helloData); err != nil {
		return err
	}
	log.Printf("agent: connected to gateway %s", c.cfg.RedactedGatewayURL())

	pingCtx, cancelPing := context.WithCancel(ctx)
	defer cancelPing()
	go c.pingLoop(pingCtx, ws)

	// writeMu only serializes the write side; coder/websocket's
	// Conn.Read/Write are each independently safe for one concurrent
	// caller, but concurrent writers must serialize themselves.
	var writeMu sync.Mutex

	// Changes is shared by all connections, so this goroutine must exit
	// before runOnce returns or it could swallow the next connection's
	// signal. A swallowed change still reaches the Gateway in the next hello.
	if c.updates != nil {
		defer c.startPush(ctx, ws, &writeMu, c.updates.Changes(), func() any {
			return proto.UpdateStatusMessage{Type: proto.TypeUpdateStatus, Update: c.updates.Status()}
		})()
	}
	if c.probes != nil {
		defer c.startPush(ctx, ws, &writeMu, c.probes.Changes(), func() any {
			return proto.ProbeStatusMessage{Type: proto.TypeProbeStatus, Probes: c.probes.Snapshot()}
		})()
	}

	// Multiple RPCs are multiplexed on this one connection, so a slow
	// handler (e.g. command.exec/command.read/process.wait blocking for
	// up to their own timeout) must never stall dispatch of other
	// in-flight requests — each request runs in its own goroutine,
	// tracked by c.wg rather than a WaitGroup scoped to this call (see
	// the Connection.wg field doc).
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		var req proto.Request
		if err := json.Unmarshal(data, &req); err != nil {
			continue // malformed frame; no wire-level nack defined, just skip
		}
		c.wg.Add(1)
		go func(req proto.Request) {
			defer c.wg.Done()
			defer func() {
				if r := recover(); r != nil {
					log.Printf("agent: recovered panic handling request %s (%s): %v\n%s", req.RequestID, req.Method, r, debug.Stack())
				}
			}()
			resp := c.dispatcher.Dispatch(ctx, &req)
			respData, err := json.Marshal(resp)
			if err != nil {
				log.Printf("agent: failed to marshal response for request %s: %v", req.RequestID, err)
				return
			}
			writeMu.Lock()
			writeErr := ws.Write(ctx, websocket.MessageText, respData)
			writeMu.Unlock()
			if writeErr != nil {
				// The connection is dead; force the blocked ws.Read above
				// to return promptly so Run() reconnects instead of
				// leaving it hanging on a transport that already failed.
				ws.CloseNow()
			}
		}(req)
	}
}

// startPush sends frame() after every signal on changes until the returned
// stop function is called. A failed write closes the connection so Run
// reconnects and the next hello reports the current state.
func (c *Connection) startPush(ctx context.Context, ws *websocket.Conn, writeMu *sync.Mutex, changes <-chan struct{}, frame func() any) (stop func()) {
	pushCtx, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		for {
			select {
			case <-pushCtx.Done():
				return
			case <-changes:
				data, err := json.Marshal(frame())
				if err != nil {
					log.Printf("agent: failed to marshal status frame: %v", err)
					continue
				}
				writeMu.Lock()
				err = ws.Write(pushCtx, websocket.MessageText, data)
				writeMu.Unlock()
				if err != nil {
					if pushCtx.Err() == nil {
						ws.CloseNow()
					}
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		done.Wait()
	}
}

// pingLoop periodically pings the Gateway so idle infra between Agent
// and Gateway doesn't silently close the connection (see runOnce). A
// failed ping closes the connection immediately. This makes runOnce's
// blocked ws.Read return and Run reconnect, instead of waiting for the
// read to hang indefinitely on a transport that's already dead.
func (c *Connection) pingLoop(ctx context.Context, ws *websocket.Conn) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
			err := ws.Ping(pingCtx)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return // runOnce is already shutting down for an unrelated reason
				}
				log.Printf("agent: keepalive ping failed: %v", err)
				ws.CloseNow()
				return
			}
		}
	}
}
