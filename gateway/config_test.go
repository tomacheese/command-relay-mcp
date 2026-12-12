package gateway

import (
	"testing"
	"time"
)

func mustLoadGatewayConfig(t *testing.T) GatewayConfig {
	t.Helper()
	cfg, err := LoadGatewayConfig()
	if err != nil {
		t.Fatalf("LoadGatewayConfig: %v", err)
	}
	return cfg
}

func TestLoadGatewayConfig_DeviceRegistryPath(t *testing.T) {
	t.Setenv("DEVICE_REGISTRY_PATH", "")
	if got := mustLoadGatewayConfig(t).DeviceRegistryPath; got != "" {
		t.Fatalf("DeviceRegistryPath = %q, want empty (memory-only) by default", got)
	}

	t.Setenv("DEVICE_REGISTRY_PATH", "/var/lib/relay/devices.json")
	if got := mustLoadGatewayConfig(t).DeviceRegistryPath; got != "/var/lib/relay/devices.json" {
		t.Fatalf("DeviceRegistryPath = %q", got)
	}
}

func TestLoadGatewayConfig_AuditLogPath(t *testing.T) {
	t.Setenv("AUDIT_LOG_PATH", "")
	if got := mustLoadGatewayConfig(t).AuditLogPath; got != "" {
		t.Fatalf("AuditLogPath = %q, want empty (standard log) by default", got)
	}

	t.Setenv("AUDIT_LOG_PATH", "/var/log/relay/audit.jsonl")
	if got := mustLoadGatewayConfig(t).AuditLogPath; got != "/var/log/relay/audit.jsonl" {
		t.Fatalf("AuditLogPath = %q", got)
	}
}

func TestLoadGatewayConfig_ShutdownGracePeriod(t *testing.T) {
	t.Setenv("SHUTDOWN_GRACE_PERIOD", "")
	if got := mustLoadGatewayConfig(t).ShutdownGracePeriod; got != 30*time.Second {
		t.Fatalf("default = %s, want 30s", got)
	}
	t.Setenv("SHUTDOWN_GRACE_PERIOD", "90s")
	if got := mustLoadGatewayConfig(t).ShutdownGracePeriod; got != 90*time.Second {
		t.Fatalf("got %s, want 90s", got)
	}
	for _, bad := range []string{"soon", "0s", "-5s", "30"} {
		t.Setenv("SHUTDOWN_GRACE_PERIOD", bad)
		if _, err := LoadGatewayConfig(); err == nil {
			t.Fatalf("SHUTDOWN_GRACE_PERIOD=%q: want error", bad)
		}
	}
}
