package e2e

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/gateway"
	"command-relay-mcp/internal/proto"
)

func waitLonger(t *testing.T, what string, ok func() bool) {
	t.Helper()
	// Longer than waitForRegistration: the reconnect backoff is never reset.
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestE2E_SecondGatewayBinary(t *testing.T) {
	const deviceID = "two-gateway-device"
	a := startRestartableGateway(t, "127.0.0.1:0", deviceID, "secret-a")
	b := startRestartableGateway(t, "127.0.0.1:0", deviceID, "secret-b")

	cmd := exec.Command(realAgentBinary(t))
	cmd.Env = append(os.Environ(),
		"DEVICE_ID="+deviceID,
		"DEVICE_SECRET=secret-a",
		"GATEWAY_URL=ws://"+a.addr+"/agent/ws",
		"DEVICE_SECRET_2=secret-b",
		"GATEWAY_URL_2=ws://"+b.addr+"/agent/ws",
		"AUTO_UPDATE_ENABLED=false",
		"HISTORY_DB_PATH="+filepath.Join(t.TempDir(), "history.db"),
		// A Windows Agent would otherwise grant sandbox access to all of C:\
		// before it connects, which outlasts the wait below on a fresh machine.
		"COMMAND_READ_ROOTS="+t.TempDir(),
	)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start agent binary: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	call := func(gw *restartableGateway) {
		t.Helper()
		waitLonger(t, "registration on "+gw.addr, func() bool {
			_, ok := gw.reg.Get(deviceID)
			return ok
		})
		session := mcpSession(t, "http://"+gw.addr+"/mcp")
		var res struct {
			Stdout string `json:"stdout"`
		}
		callToolOn(t, session, "command_exec", map[string]any{"device_id": deviceID, "command": "echo both", "kill_on_timeout": true}, &res)
		if normalizeEOL(res.Stdout) != "both\n" {
			t.Fatalf("stdout via %s = %q", gw.addr, res.Stdout)
		}
	}
	call(a)
	call(b)

	// Not restart(), which would bring the Gateway straight back.
	a.reg.CloseAll()
	_ = a.srv.Close()
	call(b)

	a.listenAndServe(t, deviceID, "secret-a")
	call(a)
}

func TestE2E_SecondGatewayStatusFanOut(t *testing.T) {
	var changed atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	prober := agent.NewProber(func(context.Context) proto.Probes {
		value := proto.SudoUnavailable
		if changed.Load() {
			value = proto.SudoAvailable
		}
		return proto.Probes{Sudo: &proto.Probe{Value: value, MeasuredAt: time.Now().UTC().Format(time.RFC3339)}}
	})
	prober.Measure(ctx)
	updates := &stubUpdates{changed: &changed, changes: make(chan struct{}, 1)}

	updateViews := agent.FanOutUpdates(ctx, updates, 2)
	probeViews := agent.FanOutProbes(ctx, prober, 2)
	var sessions []func() (string, string)
	for i := range 2 {
		reg := gateway.NewRegistry()
		ws := httptest.NewServer(gateway.NewWSServer(reg, func(string) bool { return true }))
		t.Cleanup(ws.Close)
		mcpSrv := httptest.NewServer(gateway.NewMCPMux(reg))
		t.Cleanup(mcpSrv.Close)
		session := mcpSession(t, mcpSrv.URL+"/mcp")
		cfg := agent.Config{DeviceID: "fanned", DeviceSecret: "s", GatewayURL: "ws" + ws.URL[len("http"):]}
		conn := agent.NewConnection(cfg, agent.NewDispatcher(), proto.Capabilities{}).WithUpdateSource(updateViews[i]).WithProbeSource(probeViews[i])
		go conn.Run(ctx)
		sessions = append(sessions, func() (string, string) {
			u, _ := deviceUpdate(t, session, "fanned")
			sudo := ""
			if p := deviceSudoProbe(t, session, "fanned"); p != nil {
				sudo = p.Value
			}
			return u.State, sudo
		})
	}
	both := func(state, sudo string) func() bool {
		return func() bool {
			for _, read := range sessions {
				if s, p := read(); s != state || p != sudo {
					return false
				}
			}
			return true
		}
	}
	waitLonger(t, "initial status on both", both(proto.UpdateStateUpToDate, proto.SudoUnavailable))

	changed.Store(true)
	updates.changes <- struct{}{}
	prober.Measure(ctx)
	waitLonger(t, "changed status on both", both(proto.UpdateStatePending, proto.SudoAvailable))
}

type stubUpdates struct {
	changed *atomic.Bool
	changes chan struct{}
}

func (s *stubUpdates) Status() proto.UpdateStatus {
	if s.changed.Load() {
		return proto.UpdateStatus{State: proto.UpdateStatePending}
	}
	return proto.UpdateStatus{State: proto.UpdateStateUpToDate}
}

func (s *stubUpdates) Changes() <-chan struct{} { return s.changes }
