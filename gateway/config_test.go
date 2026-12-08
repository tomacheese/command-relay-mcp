package gateway

import "testing"

func TestLoadGatewayConfig_DeviceRegistryPath(t *testing.T) {
	t.Setenv("DEVICE_REGISTRY_PATH", "")
	if got := LoadGatewayConfig().DeviceRegistryPath; got != "" {
		t.Fatalf("DeviceRegistryPath = %q, want empty (memory-only) by default", got)
	}

	t.Setenv("DEVICE_REGISTRY_PATH", "/var/lib/relay/devices.json")
	if got := LoadGatewayConfig().DeviceRegistryPath; got != "/var/lib/relay/devices.json" {
		t.Fatalf("DeviceRegistryPath = %q", got)
	}
}

func TestLoadGatewayConfig_AuditLogPath(t *testing.T) {
	t.Setenv("AUDIT_LOG_PATH", "")
	if got := LoadGatewayConfig().AuditLogPath; got != "" {
		t.Fatalf("AuditLogPath = %q, want empty (standard log) by default", got)
	}

	t.Setenv("AUDIT_LOG_PATH", "/var/log/relay/audit.jsonl")
	if got := LoadGatewayConfig().AuditLogPath; got != "/var/log/relay/audit.jsonl" {
		t.Fatalf("AuditLogPath = %q", got)
	}
}
