package e2e

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/gateway"
	"command-relay-mcp/internal/proto"
)

func persistedDeviceIDs(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Devices []struct {
			DeviceID string `json:"device_id"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range f.Devices {
		ids = append(ids, d.DeviceID)
	}
	return ids
}

func TestE2E_DeregisterRemovesStoppedDeviceFromDevicesListAndRegistryFile(t *testing.T) {
	const deviceID, secret = "uninstalled-pc", "e2e-secret"
	regPath := filepath.Join(t.TempDir(), "devices.json")
	reg, err := gateway.NewPersistentRegistry(regPath)
	if err != nil {
		t.Fatal(err)
	}
	wsSrv := httptest.NewServer(gateway.NewWSServer(reg, func(s string) bool { return s == secret }))
	t.Cleanup(wsSrv.Close)
	mcpSrv := httptest.NewServer(gateway.NewMCPMux(reg))
	t.Cleanup(mcpSrv.Close)
	session := mcpSession(t, mcpSrv.URL+"/mcp")
	gatewayURL := "ws" + wsSrv.URL[len("http"):]

	agentCtx, stopAgent := context.WithCancel(context.Background())
	t.Cleanup(stopAgent)
	d := agent.NewDispatcher()
	d.Handle(proto.MethodDevicePing, agent.Ping)
	cfg := agent.Config{DeviceID: deviceID, DeviceSecret: secret, GatewayURL: gatewayURL, AgentVersion: "e2e-test"}
	go agent.NewConnection(cfg, d, proto.Capabilities{CommandExec: true}).Run(agentCtx)
	waitForRegistration(t, reg, deviceID)

	listed := func() (found, connected bool) {
		var list gateway.DevicesListResult
		callToolOn(t, session, "devices_list", nil, &list)
		for _, dev := range list.Devices {
			if dev.DeviceID == deviceID {
				return true, dev.Connected
			}
		}
		return false, false
	}
	if found, connected := listed(); !found || !connected {
		t.Fatalf("before uninstall: found=%v connected=%v", found, connected)
	}

	// A wrong secret must not remove anything.
	bad := cfg
	bad.DeviceSecret = "wrong"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := agent.Deregister(ctx, bad); err == nil {
		t.Fatal("Deregister with a wrong secret succeeded")
	}
	if found, _ := listed(); !found {
		t.Fatal("a rejected deregistration removed the device")
	}

	// What uninstall does: stop the Agent, wait until the Gateway sees it
	// gone, then deregister.
	stopAgent()
	waitUntil(t, func() bool { _, ok := reg.Get(deviceID); return !ok })
	if err := agent.Deregister(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if found, _ := listed(); found {
		t.Fatal("device still listed after deregistration")
	}
	if ids := persistedDeviceIDs(t, regPath); len(ids) != 0 {
		t.Fatalf("registry file still lists %v", ids)
	}
}

func waitUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
