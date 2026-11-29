package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func findUpdate(reg *Registry, deviceID string) (status *proto.UpdateStatus, listed bool) {
	for _, d := range reg.List() {
		if d.DeviceID == deviceID {
			return d.Update, true
		}
	}
	return nil, false
}

func updateOf(t *testing.T, reg *Registry, deviceID string) *proto.UpdateStatus {
	t.Helper()
	status, listed := findUpdate(reg, deviceID)
	if !listed {
		t.Fatalf("device %q not listed", deviceID)
	}
	return status
}

func waitForUpdate(t *testing.T, reg *Registry, deviceID string, want proto.UpdateStatus) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ := findUpdate(reg, deviceID)
		if got != nil && *got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("update status of %q = %+v, want %+v", deviceID, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func sendUpdateStatus(t *testing.T, ws *websocket.Conn, st proto.UpdateStatus) {
	t.Helper()
	data, err := json.Marshal(proto.UpdateStatusMessage{Type: proto.TypeUpdateStatus, Update: st})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatalf("write update_status: %v", err)
	}
}

func TestDevicesList_UpdateIsUnknownForAgentThatNeverReported(t *testing.T) {
	reg := NewRegistry()
	registerBareDevice(reg, proto.Hello{DeviceID: "old-agent", OS: "linux", Arch: "amd64"})

	got := rawDevicesList(t, reg)[0]["update"]
	if want := map[string]any{"state": "unknown"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("update = %#v, want %#v", got, want)
	}
}

func TestDevicesList_ShowsHelloStatusThenPushedStatus(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()

	d := newTestDialedDeviceWithHello(t, wsSrv.URL, proto.Hello{
		Type: proto.TypeHello, DeviceID: "pine", OS: "linux", Arch: "amd64",
		Update: &proto.UpdateStatus{State: proto.UpdateStateFailed, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T01:00:00Z", LastError: "boom"},
	})
	defer d.Close()

	waitForUpdate(t, reg, "pine", proto.UpdateStatus{State: proto.UpdateStateFailed, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T01:00:00Z", LastError: "boom"})
	want := map[string]any{"state": "failed", "latest_version": "9.9.9", "last_checked_at": "2026-11-30T01:00:00Z", "last_error": "boom"}
	if got := rawDevicesList(t, reg)[0]["update"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("update after hello = %#v, want %#v", got, want)
	}

	sendUpdateStatus(t, d.ws, proto.UpdateStatus{State: proto.UpdateStateUpToDate, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T02:00:00Z"})
	waitForUpdate(t, reg, "pine", proto.UpdateStatus{State: proto.UpdateStateUpToDate, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T02:00:00Z"})
	want = map[string]any{"state": "up_to_date", "latest_version": "9.9.9", "last_checked_at": "2026-11-30T02:00:00Z"}
	if got := rawDevicesList(t, reg)[0]["update"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("update after push = %#v, want %#v", got, want)
	}
}

func TestWSServer_SanitizesPushedUpdateStatus(t *testing.T) {
	reg := NewRegistry()
	wsSrv := newFakeAgentServer(t, reg)
	defer wsSrv.Close()
	d := newTestDialedDevice(t, wsSrv.URL, "pine")
	defer d.Close()
	waitForDevice(t, reg, "pine", true)

	sendUpdateStatus(t, d.ws, proto.UpdateStatus{State: "bogus", LatestVersion: strings.Repeat("v", 600), LastCheckedAt: "yesterday", LastError: "leaked"})
	waitForUpdate(t, reg, "pine", proto.UpdateStatus{State: proto.UpdateStateUnknown, LatestVersion: strings.Repeat("v", 512)})
}

func TestRegistry_SetUpdateStatusIgnoresSupersededConnection(t *testing.T) {
	reg := NewRegistry()
	oldConn := &AgentConn{deviceID: "pine"}
	newConn := &AgentConn{deviceID: "pine"}
	reg.Register(oldConn)
	// Registered directly: Register would call oldConn.Close() on a nil ws.
	reg.conns["pine"] = newConn

	reg.SetUpdateStatus(oldConn, proto.UpdateStatus{State: proto.UpdateStateFailed, LastError: "stale"})
	if got := updateOf(t, reg, "pine"); got != nil {
		t.Fatalf("update = %+v, want the superseded connection's status ignored", got)
	}

	reg.SetUpdateStatus(newConn, proto.UpdateStatus{State: proto.UpdateStatePending, LatestVersion: "2.0.0"})
	if got := updateOf(t, reg, "pine"); got == nil || *got != (proto.UpdateStatus{State: proto.UpdateStatePending, LatestVersion: "2.0.0"}) {
		t.Fatalf("update = %+v, want pending 2.0.0", got)
	}
}

func TestRegistry_RegisterReplacesPreviousUpdateStatus(t *testing.T) {
	reg := NewRegistry()
	first := &AgentConn{deviceID: "pine", update: &proto.UpdateStatus{State: proto.UpdateStateFailed, LastError: "x"}}
	reg.Register(first)
	reg.Unregister(first)
	reg.Register(&AgentConn{deviceID: "pine"})

	if got := updateOf(t, reg, "pine"); got != nil {
		t.Fatalf("update = %+v, want nil after a reconnect from an Agent that reports none", got)
	}
}

func TestPersistentRegistry_UpdateStatusSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	conn := &AgentConn{deviceID: "pine", os: "linux", arch: "amd64"}
	reg.Register(conn)
	reg.SetUpdateStatus(conn, proto.UpdateStatus{State: proto.UpdateStateFailed, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T01:00:00Z", LastError: "boom"})
	reg.Unregister(conn)

	second, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	want := proto.UpdateStatus{State: proto.UpdateStateFailed, LatestVersion: "9.9.9", LastCheckedAt: "2026-11-30T01:00:00Z", LastError: "boom"}
	if got := updateOf(t, second, "pine"); got == nil || *got != want {
		t.Fatalf("reloaded update = %+v, want %+v", got, want)
	}
}

func TestPersistentRegistry_LoadSanitizesHandEditedUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	edited := `{"devices":[{"device_id":"old","os":"linux","arch":"amd64","agent_version":"1","capabilities":{"command_read":false,"command_exec":true,"process":true,"filesystem":true},"update":{"state":"bogus","last_error":"leaked","last_checked_at":"yesterday"},"last_seen_at":"2026-11-30T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatalf("seed registry: %v", err)
	}
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	if got := updateOf(t, reg, "old"); got == nil || *got != (proto.UpdateStatus{State: proto.UpdateStateUnknown}) {
		t.Fatalf("update = %+v, want only state unknown", got)
	}
}

func TestPersistentRegistry_FileWithoutUpdateLoadsAsUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	old := `{"devices":[{"device_id":"old","os":"linux","arch":"amd64","agent_version":"0.6.3","capabilities":{"command_read":false,"command_exec":true,"process":true,"filesystem":true},"last_seen_at":"2026-11-30T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatalf("seed registry: %v", err)
	}
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	if got := updateOf(t, reg, "old"); got != nil {
		t.Fatalf("update = %+v, want nil", got)
	}
	if got := rawDevicesList(t, reg)[0]["update"]; !reflect.DeepEqual(got, map[string]any{"state": "unknown"}) {
		t.Fatalf("devices_list update = %#v, want state unknown", got)
	}
}

// updateCheckReply answers update.check with started=true for most devices
// and with an unsupported error for the device named "disabled".
func updateCheckReply(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
	if req.Method != proto.MethodUpdateCheck {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "unexpected method " + req.Method}, true
	}
	if deviceID == "disabled" {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "auto-update is disabled: development build"}, true
	}
	return json.RawMessage(`{"started":true}`), nil, true
}

func TestDeviceUpdateCheck_RoutesToDeviceAndSurfacesErrors(t *testing.T) {
	e := newBatchEnv(t)
	pine := e.addDevice("pine", updateCheckReply)
	e.addDevice("disabled", updateCheckReply)

	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "device_update_check", Arguments: map[string]any{"device_id": "pine"}})
	if err != nil || res.IsError {
		t.Fatalf("device_update_check: err=%v res=%+v", err, res)
	}
	var out proto.UpdateCheckResult
	if err := unmarshalStructured(res.StructuredContent, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !out.Started {
		t.Fatalf("result = %+v, want started=true", out)
	}
	if got := pine.callCount(proto.MethodUpdateCheck); got != 1 {
		t.Fatalf("update.check calls on pine = %d, want 1", got)
	}

	res, err = e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "device_update_check", Arguments: map[string]any{"device_id": "disabled"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got, want := errorText(t, res), "unsupported: auto-update is disabled: development build"; got != want {
		t.Fatalf("disabled error = %q, want %q", got, want)
	}

	res, err = e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "device_update_check", Arguments: map[string]any{"device_id": "ghost"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if got, want := errorText(t, res), `device_offline: device "ghost" is offline`; got != want {
		t.Fatalf("offline error = %q, want %q", got, want)
	}
}

func TestDeviceUpdateCheck_IsNotReadOnlyAndBatchOnlyAcceptsSingleCalls(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", updateCheckReply)

	tools, err := e.session.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name != "device_update_check" {
			continue
		}
		found = true
		if tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
			t.Fatal("device_update_check must not be marked read-only")
		}
	}
	if !found {
		t.Fatal("device_update_check is not registered")
	}

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "one", "tool": "device_update_check", "arguments": map[string]any{"device_id": "a"}},
		map[string]any{"id": "many", "tool": "device_update_check", "device_ids": []string{"a"}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v, want 2", out.Results)
	}
	if one := out.Results[0]; one.Status != "ok" || one.DeviceID != "a" {
		t.Fatalf("single call = %+v, want ok on a", one)
	}
	wantErr := &BatchCallError{Code: "invalid_request", Message: `fan-out is only supported for read-only tools and command_exec, not "device_update_check"`}
	if many := out.Results[1]; many.Status != "error" || many.Error == nil || *many.Error != *wantErr {
		t.Fatalf("fan-out call = %+v (error %+v), want %+v", many, many.Error, wantErr)
	}
}
