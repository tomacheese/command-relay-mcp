package proto

import (
	"encoding/json"
	"fmt"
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

func TestArchiveMethodsMutating(t *testing.T) {
	if !IsMutatingMethod(MethodArchiveUpload) {
		t.Errorf("IsMutatingMethod(%q) = false, want true", MethodArchiveUpload)
	}
	if IsMutatingMethod(MethodDirectoryDownload) {
		t.Errorf("IsMutatingMethod(%q) = true, want false", MethodDirectoryDownload)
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

func TestCapabilitiesToolsJSON(t *testing.T) {
	data, err := json.Marshal(Capabilities{CommandExec: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "tools") {
		t.Fatalf("nil Tools must be omitted, got %s", data)
	}
	in := Capabilities{Tools: map[string]ToolSupport{"tmux_send": {Supported: false, Reason: "tmux not found on PATH"}, "git_log": {Supported: true}}}
	data, err = json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	want := `"tools":{"git_log":{"supported":true},"tmux_send":{"supported":false,"reason":"tmux not found on PATH"}}`
	if !strings.Contains(string(data), want) {
		t.Fatalf("marshaled = %s, want it to contain %s", data, want)
	}
	var out Capabilities
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Tools) != 2 || out.Tools["tmux_send"] != in.Tools["tmux_send"] || out.Tools["git_log"] != in.Tools["git_log"] {
		t.Fatalf("round trip = %+v, want %+v", out.Tools, in.Tools)
	}
}

func TestCapabilitiesSanitized(t *testing.T) {
	straddle := strings.Repeat("a", 511) + "é"
	in := Capabilities{
		CommandRead: true,
		Tools: map[string]ToolSupport{
			"":                      {Supported: true},
			strings.Repeat("k", 65): {Supported: true},
			strings.Repeat("k", 64): {Supported: true},
			"docker_ps":             {Supported: false, Reason: straddle},
		},
	}
	got := in.Sanitized()
	if len(got.Tools) != 2 {
		t.Fatalf("Tools = %+v, want the empty and oversized keys dropped", got.Tools)
	}
	if r := got.Tools["docker_ps"].Reason; r != strings.Repeat("a", 511) {
		t.Fatalf("Reason = %q, want it cut to 511 bytes on a rune boundary", r)
	}
	if len(in.Tools) != 4 || in.Tools["docker_ps"].Reason != straddle {
		t.Fatalf("Sanitized mutated the receiver: %+v", in.Tools)
	}
	if !got.CommandRead {
		t.Fatalf("other fields must be kept: %+v", got)
	}
}

func TestCapabilitiesSanitizedCapsEntriesDeterministically(t *testing.T) {
	tools := map[string]ToolSupport{}
	for i := 0; i < MaxToolEntries+10; i++ {
		tools[fmt.Sprintf("tool_%03d", i)] = ToolSupport{Supported: true}
	}
	got := Capabilities{Tools: tools}.Sanitized()
	if len(got.Tools) != MaxToolEntries {
		t.Fatalf("len = %d, want %d", len(got.Tools), MaxToolEntries)
	}
	if _, ok := got.Tools[fmt.Sprintf("tool_%03d", MaxToolEntries-1)]; !ok {
		t.Fatalf("lowest keys must be kept")
	}
	if _, ok := got.Tools[fmt.Sprintf("tool_%03d", MaxToolEntries)]; ok {
		t.Fatalf("keys past the cap must be dropped")
	}
}

func TestCapabilitiesSanitizedNilWhenNothingRemains(t *testing.T) {
	if got := (Capabilities{Tools: map[string]ToolSupport{"": {Supported: true}}}).Sanitized(); got.Tools != nil {
		t.Fatalf("Tools = %+v, want nil", got.Tools)
	}
	if got := (Capabilities{}).Sanitized(); got.Tools != nil {
		t.Fatalf("Tools = %+v, want nil", got.Tools)
	}
}
