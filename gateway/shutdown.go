package gateway

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"
)

const agentShutdownTimeout = 5 * time.Second

// GracefulShutdown stops accepting MCP calls, waits up to grace for the
// in-flight ones, then disconnects the Agents and stops the Agent endpoint.
// The order matters: closing Agent connections first would fail every
// in-flight call with a transport error, and http.Server.Shutdown does not
// track hijacked WebSocket connections, hence the explicit CloseAll.
// Calls still running when grace expires are cut off.
func GracefulShutdown(grace time.Duration, reg *Registry, mcpSrv, agentSrv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	err := mcpSrv.Shutdown(ctx)
	cancel()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			log.Printf("gateway: grace period %s expired, cutting off in-flight MCP calls", grace)
		} else {
			log.Printf("gateway: mcp server shutdown error: %v", err)
		}
		_ = mcpSrv.Close()
	}

	log.Print("gateway: disconnecting agents")
	reg.CloseAll()

	ctx, cancel = context.WithTimeout(context.Background(), agentShutdownTimeout)
	defer cancel()
	if err := agentSrv.Shutdown(ctx); err != nil {
		log.Printf("gateway: agent server shutdown error: %v", err)
		_ = agentSrv.Close()
	}
}
