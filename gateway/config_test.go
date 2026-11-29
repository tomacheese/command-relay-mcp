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
