package agent

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"time"

	"command-relay-mcp/internal/proto"
)

const tcpDefaultTimeoutMS = 3000

type TCPProbeParams struct {
	Host      string `json:"host"`
	Port      int64  `json:"port"`
	TimeoutMS *int64 `json:"timeout_ms,omitempty"`
}

// TCPProbe implements network.tcp_probe: one connection attempt that is closed
// as soon as it is established, with no data sent.
func (h *NetworkHandlers) TCPProbe(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p TCPProbeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidRequest("%v", err)
	}
	if rpcErr := validateProbeHost("host", p.Host); rpcErr != nil {
		return nil, rpcErr
	}
	if p.Port < 1 || p.Port > 65535 {
		return nil, invalidRequest("port must be between 1 and 65535, got %d", p.Port)
	}
	timeout, rpcErr := probeTimeout(p.TimeoutMS, tcpDefaultTimeoutMS)
	if rpcErr != nil {
		return nil, rpcErr
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	conn, err := dialContext(probeCtx, "tcp", net.JoinHostPort(p.Host, strconv.FormatInt(p.Port, 10)))
	result := proto.TCPProbeResult{Host: p.Host, Port: p.Port, DurationMS: time.Since(start).Milliseconds()}
	if err != nil {
		result.Error = probeFailure(ctx, probeCtx, err)
		return result, nil
	}
	result.OK = true
	result.RemoteAddress = conn.RemoteAddr().String()
	_ = conn.Close()
	return result, nil
}
