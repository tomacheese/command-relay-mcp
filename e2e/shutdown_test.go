package e2e

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/gateway"
)

func TestE2E_GracefulShutdownLetsInFlightCommandExecFinish(t *testing.T) {
	const deviceID = "shutdown-device"
	const deviceSecret = "shutdown-secret"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reg := gateway.NewRegistry()
	agentMux := http.NewServeMux()
	agentMux.Handle("/agent/ws", gateway.NewWSServer(reg, func(s string) bool { return s == deviceSecret }))
	agentSrv := &http.Server{Handler: agentMux}
	mcpMux := http.NewServeMux()
	mcpMux.Handle("/mcp", gateway.NewMCPHTTPHandlerNoAuth(reg))
	mcpSrv := &http.Server{Handler: mcpMux}

	agentLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go agentSrv.Serve(agentLn)
	go mcpSrv.Serve(ln)
	t.Cleanup(func() { agentSrv.Close(); mcpSrv.Close() })

	startTestAgent(t, deviceID, deviceSecret, "ws://"+agentLn.Addr().String()+"/agent/ws")
	waitForRegistration(t, reg, deviceID)
	session := mcpSession(t, "http://"+ln.Addr().String()+"/mcp")

	type outcome struct {
		res agent.CommandExecResult
	}
	done := make(chan outcome, 1)
	go func() {
		var res agent.CommandExecResult
		callToolOn(t, session, "command_exec", map[string]any{
			"device_id": deviceID, "command": cmdSleepThenEcho(1000, "drained-ok"), "kill_on_timeout": false,
		}, &res)
		done <- outcome{res}
	}()

	time.Sleep(300 * time.Millisecond) // let the call reach the Agent
	shutdownReturned := make(chan struct{})
	go func() {
		gateway.GracefulShutdown(10*time.Second, reg, mcpSrv, agentSrv)
		close(shutdownReturned)
	}()

	select {
	case o := <-done:
		if o.res.ExitCode == nil || *o.res.ExitCode != 0 || !strings.Contains(o.res.Stdout, "drained-ok") {
			t.Fatalf("in-flight command_exec result = %+v, want exit 0 and stdout containing drained-ok", o.res)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("command_exec never returned")
	}
	select {
	case <-shutdownReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("GracefulShutdown did not return after the call finished")
	}
	if _, ok := reg.Get(deviceID); ok {
		t.Fatal("agent should be disconnected after shutdown")
	}
}
