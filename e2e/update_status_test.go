package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/gateway"
	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/selfupdate"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// startUpdateAgent connects a minimal Agent (ping and update.check only) whose
// auto-update state comes from a real selfupdate.Controller.
func startUpdateAgent(t *testing.T, deviceID, gatewayURL string, opts selfupdate.Options) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ctl := selfupdate.Start(ctx, opts)

	d := agent.NewDispatcher()
	d.Handle(proto.MethodDevicePing, agent.Ping)
	d.Handle(proto.MethodUpdateCheck, agent.NewUpdateHandlers(ctl).Check)

	cfg := agent.Config{DeviceID: deviceID, DeviceSecret: "e2e-secret", GatewayURL: gatewayURL, AgentVersion: opts.CurrentVersion}
	go agent.NewConnection(cfg, d, proto.Capabilities{CommandExec: true}).WithUpdateSource(ctl).Run(ctx)
}

func deviceUpdate(t *testing.T, session *mcp.ClientSession, deviceID string) (gateway.UpdateSummary, bool) {
	t.Helper()
	var list gateway.DevicesListResult
	callToolOn(t, session, "devices_list", nil, &list)
	for _, d := range list.Devices {
		if d.DeviceID == deviceID {
			return d.Update, true
		}
	}
	return gateway.UpdateSummary{}, false
}

func waitForUpdateState(t *testing.T, session *mcp.ClientSession, deviceID, state string) gateway.UpdateSummary {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, listed := deviceUpdate(t, session, deviceID)
		if listed && got.State == state {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("device %q update = %+v (listed=%v), want state %q", deviceID, got, listed, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// triggerUpdateCheck calls device_update_check until a check is queued; a
// trigger that lands while the previous check is still releasing its claim
// reports started=false.
func triggerUpdateCheck(t *testing.T, session *mcp.ClientSession, deviceID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var out proto.UpdateCheckResult
		callToolOn(t, session, "device_update_check", map[string]any{"device_id": deviceID}, &out)
		if out.Started {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("device_update_check on %q never started a check", deviceID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestE2E_UpdateStatusAndManualTrigger(t *testing.T) {
	// The release server never offers an installable archive, so a newer
	// release fails before any binary is touched.
	var release atomic.Value
	release.Store("500")
	releases := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch release.Load().(string) {
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "current":
			w.Write([]byte(`{"tag_name":"v0.0.1","assets":[]}`))
		case "newer":
			w.Write([]byte(`{"tag_name":"v9.9.9","assets":[]}`))
		}
	}))
	t.Cleanup(releases.Close)

	reg := gateway.NewRegistry()
	wsSrv := httptest.NewServer(gateway.NewWSServer(reg, func(secret string) bool { return secret == "e2e-secret" }))
	t.Cleanup(wsSrv.Close)
	mcpSrv := httptest.NewServer(gateway.NewMCPMux(reg))
	t.Cleanup(mcpSrv.Close)
	session := mcpSession(t, mcpSrv.URL+"/mcp")
	gatewayURL := "ws" + wsSrv.URL[len("http"):]

	startUpdateAgent(t, "updater", gatewayURL, selfupdate.Options{
		Enabled: true, CurrentVersion: "0.0.1", Interval: time.Hour, ReleasesAPIURL: releases.URL,
	})
	startUpdateAgent(t, "off", gatewayURL, selfupdate.Options{Enabled: false, CurrentVersion: "0.0.1"})

	failed := waitForUpdateState(t, session, "updater", proto.UpdateStateFailed)
	if !strings.Contains(failed.LastError, "unexpected status 500") || failed.LastCheckedAt == "" {
		t.Fatalf("failed update = %+v, want the HTTP 500 error and last_checked_at", failed)
	}

	release.Store("current")
	triggerUpdateCheck(t, session, "updater")
	upToDate := waitForUpdateState(t, session, "updater", proto.UpdateStateUpToDate)
	if upToDate.LatestVersion != "0.0.1" || upToDate.LastError != "" {
		t.Fatalf("up_to_date update = %+v, want latest 0.0.1 and no error", upToDate)
	}

	release.Store("newer")
	triggerUpdateCheck(t, session, "updater")
	var newer gateway.UpdateSummary
	deadline := time.Now().Add(5 * time.Second)
	for {
		newer, _ = deviceUpdate(t, session, "updater")
		if newer.State == proto.UpdateStateFailed && newer.LatestVersion == "9.9.9" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("update after a newer release = %+v, want failed with latest 9.9.9", newer)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(newer.LastError, "no asset named") {
		t.Fatalf("last_error = %q, want it to name the missing release asset", newer.LastError)
	}

	waitForUpdateState(t, session, "off", proto.UpdateStateDisabled)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "device_update_check", Arguments: map[string]any{"device_id": "off"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatalf("device_update_check on a disabled Agent succeeded: %+v", res.StructuredContent)
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	if got, want := text.Text, "unsupported: auto-update is disabled: AUTO_UPDATE_ENABLED is false"; got != want {
		t.Fatalf("disabled error = %q, want %q", got, want)
	}
}
