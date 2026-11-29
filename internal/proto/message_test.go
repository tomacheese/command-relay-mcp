package proto

import (
	"encoding/json"
	"testing"
)

func TestRequestRoundTrip(t *testing.T) {
	req, err := NewRequest(MethodDevicePing, map[string]string{"device_id": "pine"})
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.RequestID = "req-1"

	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var got Request
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Type != "request" || got.Method != MethodDevicePing || got.RequestID != "req-1" {
		t.Fatalf("got %+v", got)
	}

	var params map[string]string
	if err := json.Unmarshal(got.Params, &params); err != nil {
		t.Fatalf("params unmarshal: %v", err)
	}
	if params["device_id"] != "pine" {
		t.Fatalf("params = %+v", params)
	}
}

func TestTmuxMethodsAreMutating(t *testing.T) {
	for _, method := range []string{MethodTmuxSend, MethodTmuxNewSession, MethodTmuxKillSession} {
		if !IsMutatingMethod(method) {
			t.Errorf("IsMutatingMethod(%q) = false, want true", method)
		}
	}
	if IsMutatingMethod(MethodReadQuery) {
		t.Errorf("IsMutatingMethod(%q) = true, want false", MethodReadQuery)
	}
}

func TestFileUploadIsMutating(t *testing.T) {
	if !IsMutatingMethod(MethodFileUpload) {
		t.Errorf("IsMutatingMethod(%q) = false, want true", MethodFileUpload)
	}
}

func TestResponseErrorRoundTrip(t *testing.T) {
	resp := Response{Type: "response", RequestID: "req-1", Error: &RPCError{Code: ErrProcessNotFound, Message: "no such process"}}
	data, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var got Response
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Error == nil || got.Error.Code != ErrProcessNotFound {
		t.Fatalf("got %+v", got)
	}
}

func TestCapabilitiesJSONOmitsUnreportedFields(t *testing.T) {
	data, err := json.Marshal(Capabilities{CommandExec: true})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"command_read":false,"command_exec":true,"process":false,"filesystem":false}`
	if string(data) != want {
		t.Fatalf("json = %s, want %s", data, want)
	}

	var got Capabilities
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Docker != nil || got.Tmux != nil || got.SandboxUnavailableReason != "" {
		t.Fatalf("unreported fields decoded as set: %+v", got)
	}
}

func TestCapabilitiesJSONRoundTripsReportedFields(t *testing.T) {
	yes, no := true, false
	in := Capabilities{CommandExec: true, Docker: &yes, Tmux: &no, SandboxUnavailableReason: "why"}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"command_read":false,"command_exec":true,"process":false,"filesystem":false,"docker":true,"tmux":false,"sandbox_unavailable_reason":"why"}`
	if string(data) != want {
		t.Fatalf("json = %s, want %s", data, want)
	}

	var got Capabilities
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Docker == nil || !*got.Docker || got.Tmux == nil || *got.Tmux || got.SandboxUnavailableReason != "why" {
		t.Fatalf("got %+v", got)
	}
}
