package proto

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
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

func TestHelloUpdateIsOmittedWhenNil(t *testing.T) {
	data, err := json.Marshal(Hello{Type: TypeHello, DeviceID: "pine"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if _, ok := m["update"]; ok {
		t.Fatalf("hello JSON has an update key: %s", data)
	}
}

func TestHelloUpdateRoundTrip(t *testing.T) {
	in := Hello{Type: TypeHello, DeviceID: "pine", Update: &UpdateStatus{
		State: UpdateStateFailed, LatestVersion: "1.2.3", LastCheckedAt: "2026-11-30T01:02:03Z", LastError: "boom",
	}}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	const want = `"update":{"state":"failed","latest_version":"1.2.3","last_checked_at":"2026-11-30T01:02:03Z","last_error":"boom"}`
	if !strings.Contains(string(data), want) {
		t.Fatalf("hello JSON = %s, want it to contain %s", data, want)
	}
	var got Hello
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if got.Update == nil || *got.Update != *in.Update {
		t.Fatalf("round trip = %+v, want %+v", got.Update, in.Update)
	}
}

func TestUpdateCheckIsNotMutating(t *testing.T) {
	if IsMutatingMethod(MethodUpdateCheck) {
		t.Errorf("IsMutatingMethod(%q) = true, want false", MethodUpdateCheck)
	}
}

func TestUpdateStatusSanitized(t *testing.T) {
	long := strings.Repeat("a", 600)
	// "あ" is 3 bytes: 511 ASCII bytes plus it straddles the 512-byte limit.
	straddle := strings.Repeat("a", 511) + "あ"

	tests := []struct {
		name string
		in   UpdateStatus
		want UpdateStatus
	}{
		{"unknown state is mapped to unknown", UpdateStatus{State: "bogus", LastError: "x"}, UpdateStatus{State: UpdateStateUnknown}},
		{"empty state is mapped to unknown", UpdateStatus{}, UpdateStatus{State: UpdateStateUnknown}},
		{"error kept while failed", UpdateStatus{State: UpdateStateFailed, LastError: "boom"}, UpdateStatus{State: UpdateStateFailed, LastError: "boom"}},
		{"error dropped unless failed", UpdateStatus{State: UpdateStateUpToDate, LastError: "boom"}, UpdateStatus{State: UpdateStateUpToDate}},
		{"long error truncated", UpdateStatus{State: UpdateStateFailed, LastError: long}, UpdateStatus{State: UpdateStateFailed, LastError: long[:512]}},
		{"truncation keeps UTF-8 valid", UpdateStatus{State: UpdateStateFailed, LastError: straddle}, UpdateStatus{State: UpdateStateFailed, LastError: strings.Repeat("a", 511)}},
		{"long version truncated", UpdateStatus{State: UpdateStatePending, LatestVersion: long}, UpdateStatus{State: UpdateStatePending, LatestVersion: long[:512]}},
		{"bad timestamp dropped", UpdateStatus{State: UpdateStateUpToDate, LastCheckedAt: "yesterday"}, UpdateStatus{State: UpdateStateUpToDate}},
		{"timestamp converted to UTC", UpdateStatus{State: UpdateStateUpToDate, LastCheckedAt: "2026-11-30T10:00:00+09:00"}, UpdateStatus{State: UpdateStateUpToDate, LastCheckedAt: "2026-11-30T01:00:00Z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.in.Sanitized()
			if got != tt.want {
				t.Fatalf("Sanitized() = %+v, want %+v", got, tt.want)
			}
			if again := got.Sanitized(); again != got {
				t.Fatalf("Sanitized is not idempotent: %+v then %+v", got, again)
			}
			if !utf8.ValidString(got.LastError) || !utf8.ValidString(got.LatestVersion) {
				t.Fatalf("Sanitized produced invalid UTF-8: %+v", got)
			}
		})
	}
}

func TestSearchMethodsAreNotMutating(t *testing.T) {
	for _, method := range []string{MethodFileSearch, MethodContentGrep} {
		if IsMutatingMethod(method) {
			t.Errorf("IsMutatingMethod(%q) = true, want false", method)
		}
	}
}
