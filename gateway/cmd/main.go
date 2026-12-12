// Command gateway is the Gateway entry point. It lives in its own
// subdirectory so package main can coexist with package gateway's own
// files (config.go, registry.go, ...) in the gateway/ directory.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"

	"command-relay-mcp/gateway"
)

func main() {
	cfg, err := gateway.LoadGatewayConfig()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	reg := gateway.NewRegistry()
	if cfg.DeviceRegistryPath != "" {
		var err error
		if reg, err = gateway.NewPersistentRegistry(cfg.DeviceRegistryPath); err != nil {
			log.Fatal(err)
		}
	}

	auditLog, err := gateway.NewAuditLog(cfg.AuditLogPath)
	if err != nil {
		log.Fatal(err)
	}
	defer auditLog.Close()

	verify := func(secret string) bool {
		return cfg.AgentSecret != "" && subtle.ConstantTimeCompare([]byte(cfg.AgentSecret), []byte(secret)) == 1
	}

	log.Print("gateway: MCP endpoint has NO AUTHENTICATION — do not expose it to an untrusted network")

	agentSrv := &http.Server{Addr: cfg.AgentListenAddress, Handler: gateway.NewWSServer(reg, verify)}
	mcpSrv := &http.Server{Addr: cfg.MCPListenAddress, Handler: gateway.NewMCPMux(reg, gateway.WithAuditLog(auditLog))}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		log.Printf("gateway: shutting down, waiting up to %s for in-flight calls", cfg.ShutdownGracePeriod)
		gateway.GracefulShutdown(cfg.ShutdownGracePeriod, reg, mcpSrv, agentSrv)
	}()

	go func() {
		log.Printf("gateway: agent endpoint listening on %s", cfg.AgentListenAddress)
		if err := agentSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	log.Printf("gateway: mcp endpoint listening on %s", cfg.MCPListenAddress)
	if err := mcpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	// ListenAndServe returns as soon as Shutdown begins; exiting here would
	// cut off the calls Shutdown is still waiting for.
	<-shutdownDone
}
