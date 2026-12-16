package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// pingInterval is how often readLoop pings the Agent while otherwise
// idle. Infra between Agent and Gateway (reverse proxies, Cloudflare,
// etc.) can silently close an idle connection without this.
// Overridden by tests to a much shorter interval.
var pingInterval = 30 * time.Second

// pingTimeout bounds how long a single keepalive ping waits for its pong
// before being treated as a failed connection. Overridden by tests.
var pingTimeout = 10 * time.Second

// AgentConn wraps one Agent's WebSocket connection and multiplexes
// Gateway-initiated RPCs on it, correlated by request_id.
type AgentConn struct {
	deviceID     string
	os, arch     string
	agentVersion string
	capabilities proto.Capabilities
	// update is the status from the hello (sanitized); nil for an Agent
	// that predates update reporting.
	update *proto.UpdateStatus
	// onUpdate receives every later update_status frame; nil ignores them.
	onUpdate func(proto.UpdateStatus)
	// probes is the hello's measured probes (sanitized); nil for an Agent
	// that reports none.
	probes *proto.Probes
	// onProbes receives every later probe_status frame; nil ignores them.
	onProbes func(proto.Probes)
	// onDeregister handles a deregister frame naming deviceID and reports
	// whether the device was removed; nil rejects every such frame.
	onDeregister func(deviceID string) bool

	ws      *websocket.Conn
	writeMu sync.Mutex // coder/websocket requires concurrent writers to serialize themselves
	nextID  atomic.Uint64
	mu      sync.Mutex
	pending map[string]chan *proto.Response
	closed  chan struct{}
}

func newAgentConn(ws *websocket.Conn, hello proto.Hello) *AgentConn {
	c := &AgentConn{
		deviceID: hello.DeviceID, os: hello.OS, arch: hello.Arch, agentVersion: hello.AgentVersion, capabilities: hello.Capabilities.Sanitized(),
		ws: ws, pending: make(map[string]chan *proto.Response), closed: make(chan struct{}),
	}
	if hello.Update != nil {
		clean := hello.Update.Sanitized()
		c.update = &clean
	}
	if hello.Probes != nil {
		if clean := hello.Probes.Sanitized(); !clean.IsEmpty() {
			c.probes = &clean
		}
	}
	return c
}

func (c *AgentConn) DeviceID() string { return c.deviceID }

// Call sends a request and blocks for the matching response, ctx
// cancellation, or connection loss: transport loss maps to
// execution_unknown, which the MCP layer surfaces as an error here.
func (c *AgentConn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	req, err := proto.NewRequest(method, params)
	if err != nil {
		return nil, err
	}
	req.RequestID = fmt.Sprintf("%d", c.nextID.Add(1))

	ch := make(chan *proto.Response, 1)
	c.mu.Lock()
	c.pending[req.RequestID] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, req.RequestID)
		c.mu.Unlock()
	}()

	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	c.writeMu.Lock()
	writeErr := c.ws.Write(ctx, websocket.MessageText, data)
	c.writeMu.Unlock()
	if writeErr != nil {
		if ctx.Err() == nil {
			// A pingLoop-triggered CloseNow can race a concurrent Call, failing
			// the Write directly before the c.closed branch below can log it.
			log.Printf("gateway: transport failure: write to device %q failed mid-call for %s: %v", c.deviceID, method, writeErr)
		}
		return nil, writeErr
	}

	select {
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	case <-ctx.Done():
		// This is the "transport timeout" case — the request/response round
		// trip itself didn't complete in time, distinct from a
		// command/process wait timeout (which surfaces as timed_out:true in
		// the result, not a protocol error).
		return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "RPC timed out waiting for a response"}
	case <-c.closed:
		log.Printf("gateway: transport failure: connection to device %q lost mid-call for %s", c.deviceID, method)
		if proto.IsMutatingMethod(method) {
			return nil, &proto.RPCError{Code: proto.ErrExecutionUnknown, Message: "connection lost while an execution was in flight; its outcome is unknown"}
		}
		return nil, &proto.RPCError{Code: proto.ErrTransportLost, Message: "the underlying transport was lost"}
	}
}

// readLoop dispatches incoming responses to their waiting Call; it owns
// the read side of the connection until it errors or ctx is done.
func (c *AgentConn) readLoop(ctx context.Context) error {
	defer close(c.closed)
	pingCtx, cancelPing := context.WithCancel(ctx)
	defer cancelPing()
	go c.pingLoop(pingCtx)
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			return err
		}
		var resp proto.Response
		if err := json.Unmarshal(data, &resp); err != nil {
			log.Printf("gateway: malformed RPC response from device %q: %v", c.deviceID, err)
			continue
		}
		if resp.Type == proto.TypeUpdateStatus {
			c.handleUpdateStatus(data)
			continue
		}
		if resp.Type == proto.TypeProbeStatus {
			c.handleProbeStatus(data)
			continue
		}
		if resp.Type == proto.TypeDeregister {
			return c.handleDeregister(ctx, data)
		}
		c.mu.Lock()
		ch, ok := c.pending[resp.RequestID]
		c.mu.Unlock()
		if ok {
			ch <- &resp
		}
	}
}

func (c *AgentConn) handleUpdateStatus(data []byte) {
	var msg proto.UpdateStatusMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		log.Printf("gateway: malformed update_status from device %q: %v", c.deviceID, err)
		return
	}
	if c.onUpdate != nil {
		c.onUpdate(msg.Update)
	}
}

func (c *AgentConn) handleProbeStatus(data []byte) {
	var msg proto.ProbeStatusMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		log.Printf("gateway: malformed probe_status from device %q: %v", c.deviceID, err)
		return
	}
	if c.onProbes != nil {
		c.onProbes(msg.Probes)
	}
}

// handleDeregister ends the session: an accepted frame is acknowledged and the
// connection closed normally (nil ends readLoop), a rejected one closes it
// with a policy violation and no ack.
func (c *AgentConn) handleDeregister(ctx context.Context, data []byte) error {
	var msg proto.DeregisterMessage
	err := json.Unmarshal(data, &msg)
	if err == nil && c.onDeregister != nil && c.onDeregister(msg.DeviceID) {
		ack, _ := json.Marshal(proto.DeregisterAckMessage{Type: proto.TypeDeregisterAck})
		c.writeMu.Lock()
		writeErr := c.ws.Write(ctx, websocket.MessageText, ack)
		c.writeMu.Unlock()
		if writeErr != nil {
			log.Printf("gateway: ack to deregistered device %q failed: %v", c.deviceID, writeErr)
		}
		c.Close()
		return nil
	}
	log.Printf("gateway: rejected deregister from device %q for %q", c.deviceID, msg.DeviceID)
	c.ws.Close(websocket.StatusPolicyViolation, "deregister rejected")
	return fmt.Errorf("deregister rejected")
}

// pingLoop periodically pings the Agent so idle infra between Agent and
// Gateway doesn't silently close the connection (see readLoop). A failed
// ping closes the connection immediately. This makes readLoop's blocked
// ws.Read return, instead of hanging indefinitely on a transport that's
// already dead.
func (c *AgentConn) pingLoop(ctx context.Context) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
			err := c.ws.Ping(pingCtx)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return // readLoop is already shutting down for an unrelated reason
				}
				log.Printf("gateway: keepalive ping to device %q failed: %v", c.deviceID, err)
				c.ws.CloseNow()
				return
			}
		}
	}
}

func (c *AgentConn) Close() error {
	return c.ws.Close(websocket.StatusNormalClosure, "closing")
}
