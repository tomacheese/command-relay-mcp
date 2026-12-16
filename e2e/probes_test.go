package e2e

import (
	"context"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/gateway"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func deviceSudoProbe(t *testing.T, session *mcp.ClientSession, deviceID string) *proto.Probe {
	t.Helper()
	var list gateway.DevicesListResult
	callToolOn(t, session, "devices_list", nil, &list)
	for _, d := range list.Devices {
		if d.DeviceID == deviceID && d.Capabilities.Probes != nil {
			return d.Capabilities.Probes.Sudo
		}
	}
	return nil
}

func waitForSudoProbe(t *testing.T, session *mcp.ClientSession, deviceID, value string) *proto.Probe {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := deviceSudoProbe(t, session, deviceID); got != nil && got.Value == value {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("device %q sudo probe = %+v, want value %q", deviceID, deviceSudoProbe(t, session, deviceID), value)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestE2E_MeasuredProbesReachDevicesListAndRefresh(t *testing.T) {
	reg := gateway.NewRegistry()
	wsSrv := httptest.NewServer(gateway.NewWSServer(reg, func(secret string) bool { return secret == "e2e-secret" }))
	t.Cleanup(wsSrv.Close)
	mcpSrv := httptest.NewServer(gateway.NewMCPMux(reg))
	t.Cleanup(mcpSrv.Close)
	session := mcpSession(t, mcpSrv.URL+"/mcp")

	var runs atomic.Int32
	prober := agent.NewProber(func(context.Context) proto.Probes {
		value, reason := proto.SudoAvailable, ""
		if runs.Add(1) == 1 {
			value, reason = proto.SudoUnavailable, "sudo: a password is required"
		}
		return proto.Probes{Sudo: &proto.Probe{Value: value, Reason: reason, MeasuredAt: time.Now().UTC().Format(time.RFC3339)}}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	prober.Measure(ctx)

	d := agent.NewDispatcher()
	d.Handle(proto.MethodDevicePing, agent.Ping)
	cfg := agent.Config{DeviceID: "probed", DeviceSecret: "e2e-secret", GatewayURL: "ws" + wsSrv.URL[len("http"):]}
	go agent.NewConnection(cfg, d, proto.Capabilities{CommandExec: true}).WithProbeSource(prober).Run(ctx)

	first := waitForSudoProbe(t, session, "probed", proto.SudoUnavailable)
	if first.Reason != "sudo: a password is required" || first.MeasuredAt == "" {
		t.Fatalf("first probe = %+v, want the reason and a measured_at", first)
	}

	prober.Measure(ctx)
	if got := waitForSudoProbe(t, session, "probed", proto.SudoAvailable); got.Reason != "" {
		t.Fatalf("refreshed probe = %+v, want no reason", got)
	}
}
