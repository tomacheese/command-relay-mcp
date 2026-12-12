package gateway

import (
	"fmt"
	"os"
	"time"
)

// GatewayConfig holds every Gateway setting, sourced from environment
// variables. MCPListenAddress and AgentListenAddress are separate ports so
// an operator can expose /mcp (no authentication) through a public
// tunnel while keeping /agent/ws on a port scoped to Agents only.
type GatewayConfig struct {
	MCPListenAddress   string
	AgentListenAddress string
	AgentSecret        string // shared secret every Agent must present
	// DeviceRegistryPath enables persisting the known-device list to this
	// JSON file; empty keeps it in memory only.
	DeviceRegistryPath string
	// AuditLogPath is the append-only file for tool-call audit records;
	// empty writes them to the standard log.
	AuditLogPath string
	// ShutdownGracePeriod bounds how long SIGINT/SIGTERM waits for in-flight
	// MCP calls before they are cut off.
	ShutdownGracePeriod time.Duration
}

const defaultShutdownGracePeriod = 30 * time.Second

func LoadGatewayConfig() (GatewayConfig, error) {
	grace := defaultShutdownGracePeriod
	if v := os.Getenv("SHUTDOWN_GRACE_PERIOD"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return GatewayConfig{}, fmt.Errorf("invalid SHUTDOWN_GRACE_PERIOD %q: %w", v, err)
		}
		if d <= 0 {
			return GatewayConfig{}, fmt.Errorf("invalid SHUTDOWN_GRACE_PERIOD %q: must be positive", v)
		}
		grace = d
	}
	return GatewayConfig{
		MCPListenAddress:    envOr("MCP_LISTEN_ADDRESS", ":8080"),
		AgentListenAddress:  envOr("AGENT_LISTEN_ADDRESS", ":8081"),
		AgentSecret:         os.Getenv("AGENT_SHARED_SECRET"),
		DeviceRegistryPath:  os.Getenv("DEVICE_REGISTRY_PATH"),
		AuditLogPath:        os.Getenv("AUDIT_LOG_PATH"),
		ShutdownGracePeriod: grace,
	}, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
