package gateway

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var guiInputToolNames = []string{"window_list", "window_focus", "keyboard_send", "mouse_click"}

var guiInputFixtures = map[string]any{
	proto.MethodWindowList: proto.WindowListResult{Foreground: 66, Windows: []proto.Window{{
		Handle: 66, PID: 12, Process: "notepad.exe", Title: "a - Notepad",
		Rect: proto.WindowRect{Left: 10, Top: 20, Width: 300, Height: 200}, Foreground: true,
	}}},
	proto.MethodWindowFocus:  proto.Window{Handle: 66, PID: 12, Process: "notepad.exe", Title: "a - Notepad", Foreground: true},
	proto.MethodKeyboardSend: proto.KeyboardSendResult{StepsSent: 2, UnitsSent: 5},
	proto.MethodMouseClick:   proto.MouseClickResult{X: 3, Y: 4, ScreenX: 13, ScreenY: 24},
}

// addGUIInputDevice answers every window and input method with its fixture and
// records the last params per method.
func addGUIInputDevice(e *batchEnv, id string) (params map[string]string, calls *int) {
	var mu sync.Mutex
	params = map[string]string{}
	n := 0
	e.addDevice(id, func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		fixture, ok := guiInputFixtures[req.Method]
		if !ok {
			return nil, nil, false
		}
		mu.Lock()
		params[req.Method], n = string(req.Params), n+1
		mu.Unlock()
		raw, err := json.Marshal(fixture)
		if err != nil {
			panic(err)
		}
		return raw, nil, true
	})
	return params, &n
}

func TestGUIInputToolsAnnotations(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	found := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		found[tool.Name] = tool
	}
	for _, name := range guiInputToolNames {
		tool := found[name]
		if tool == nil {
			t.Fatalf("%s is not listed", name)
		}
		readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		if want := name == "window_list"; readOnly != want {
			t.Errorf("%s read-only = %v, want %v", name, readOnly, want)
		}
	}
}

func TestGUIInputToolsForwardParamsAndReturnTheAgentResult(t *testing.T) {
	e := newBatchEnv(t)
	params, _ := addGUIInputDevice(e, "win")
	cases := []struct {
		tool   string
		method string
		args   map[string]any
		params string
		field  string
		want   float64
	}{
		{"window_list", proto.MethodWindowList, map[string]any{"process": "notepad"}, `{"process":"notepad"}`, "foreground", 66},
		{"window_focus", proto.MethodWindowFocus, map[string]any{"window": 66}, `{"window":66}`, "handle", 66},
		{"keyboard_send", proto.MethodKeyboardSend, map[string]any{"window": 66, "steps": []any{map[string]any{"text": "hi"}, map[string]any{"key": "Ctrl+S"}}},
			`{"window":66,"steps":[{"text":"hi"},{"key":"Ctrl+S"}]}`, "units_sent", 5},
		{"mouse_click", proto.MethodMouseClick, map[string]any{"window": 66, "x": 3, "y": 4, "button": "right"}, `{"window":66,"x":3,"y":4,"button":"right"}`, "screen_x", 13},
		{"window_focus elevated", proto.MethodWindowFocus, map[string]any{"window": 66, "elevated": true}, `{"window":66,"elevated":true}`, "handle", 66},
		{"keyboard_send elevated", proto.MethodKeyboardSend, map[string]any{"window": 66, "steps": []any{map[string]any{"key": "Escape"}}, "elevated": true},
			`{"window":66,"steps":[{"key":"Escape"}],"elevated":true}`, "units_sent", 5},
		{"mouse_click elevated", proto.MethodMouseClick, map[string]any{"window": 66, "x": 3, "y": 4, "elevated": true}, `{"window":66,"x":3,"y":4,"elevated":true}`, "screen_x", 13},
		{"mouse_click elevated false", proto.MethodMouseClick, map[string]any{"window": 66, "x": 3, "y": 4, "elevated": false}, `{"window":66,"x":3,"y":4}`, "screen_x", 13},
	}
	for _, c := range cases {
		c.args["device_id"] = "win"
		tool := strings.TrimSuffix(strings.TrimSuffix(c.tool, " elevated false"), " elevated")
		res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: tool, Arguments: c.args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", c.tool, err, res)
		}
		if params[c.method] != c.params {
			t.Errorf("%s: Agent params = %s, want %s", c.tool, params[c.method], c.params)
		}
		var got map[string]any
		if err := unmarshalStructured(res.StructuredContent, &got); err != nil || got[c.field] != c.want {
			t.Errorf("%s: structured %s = %v (err %v), want %v", c.tool, c.field, got[c.field], err, c.want)
		}
	}
}

func TestGUIInputToolsRejectBadArgumentsBeforeTheDeviceCall(t *testing.T) {
	e := newBatchEnv(t)
	_, calls := addGUIInputDevice(e, "win")
	step := func(k, v string) []any { return []any{map[string]any{k: v}} }
	cases := []struct {
		name string
		tool string
		args map[string]any
		msg  string
	}{
		{"list limit", "window_list", map[string]any{"limit": 500}, "limit must be 1 to 200, got 500"},
		{"focus nothing", "window_focus", map[string]any{}, "window or at least one of process and title is required"},
		{"focus both", "window_focus", map[string]any{"window": 5, "title": "x"}, "window and the process/title filters are mutually exclusive"},
		{"keyboard unknown key", "keyboard_send", map[string]any{"window": 5, "steps": step("key", "Meta+A")}, `step 0: unknown key "Meta" in key chord "Meta+A"`},
		{"keyboard no steps", "keyboard_send", map[string]any{"window": 5, "steps": []any{}}, "steps must have 1 to 64 entries, got 0"},
		{"keyboard window", "keyboard_send", map[string]any{"window": 0, "steps": step("text", "a")}, "window is required"},
		{"mouse button", "mouse_click", map[string]any{"window": 5, "x": 1, "y": 1, "button": "back"}, `button must be "left", "right" or "middle", got "back"`},
		{"mouse negative", "mouse_click", map[string]any{"window": 5, "x": -1, "y": 1}, "x and y are relative to the window's top-left corner and must not be negative, got -1, 1"},
		{"mouse clicks", "mouse_click", map[string]any{"window": 5, "x": 1, "y": 1, "clicks": 3}, "clicks must be 1 or 2, got 3"},
	}
	for _, c := range cases {
		c.args["device_id"] = "win"
		res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: CallTool: %v", c.name, err)
		}
		if want := "invalid_request: " + c.msg; errorText(t, res) != want {
			t.Errorf("%s: error = %q, want %q", c.name, errorText(t, res), want)
		}
	}
	if *calls != 0 {
		t.Fatalf("the device was called %d times for invalid arguments", *calls)
	}
}

func TestGUIInputToolsSurfaceAgentErrors(t *testing.T) {
	codes := []string{
		proto.ErrWindowNotFound, proto.ErrAmbiguousWindow, proto.ErrFocusFailed, proto.ErrTargetMismatch, proto.ErrTargetElevated,
		proto.ErrInputFailed, proto.ErrSecureDesktopActive, proto.ErrNoInteractiveSession, proto.ErrCaptureHelperUnavailable, proto.ErrTimeout,
	}
	for _, code := range codes {
		e := newBatchEnv(t)
		e.addDevice("win", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
			return nil, &proto.RPCError{Code: code, Message: "reason"}, true
		})
		res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "mouse_click", Arguments: map[string]any{"device_id": "win", "window": 5, "x": 1, "y": 1}})
		if err != nil {
			t.Fatalf("%s: CallTool: %v", code, err)
		}
		if want := code + ": reason"; errorText(t, res) != want {
			t.Errorf("error = %q, want %q", errorText(t, res), want)
		}
	}
}

func TestGUIInputToolDescriptionsNameTheirErrorCodes(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	common := []string{proto.ErrNoInteractiveSession, proto.ErrSecureDesktopActive, proto.ErrCaptureHelperUnavailable, proto.ErrTimeout, proto.ErrInputFailed}
	specific := map[string][]string{
		"window_list":   {"target_elevated"},
		"window_focus":  {proto.ErrAmbiguousWindow, proto.ErrWindowNotFound, proto.ErrFocusFailed},
		"keyboard_send": {proto.ErrTargetMismatch, proto.ErrWindowNotFound, proto.ErrTargetElevated, proto.ErrInvalidRequest, "execution_unknown"},
		"mouse_click":   {proto.ErrTargetMismatch, proto.ErrWindowNotFound, proto.ErrTargetElevated, proto.ErrInvalidRequest, "execution_unknown"},
	}
	for _, tool := range tools.Tools {
		want, ok := specific[tool.Name]
		if !ok {
			continue
		}
		for _, code := range append(append([]string{}, common...), want...) {
			if !strings.Contains(tool.Description, code) {
				t.Errorf("%s description does not mention %q", tool.Name, code)
			}
		}
	}
}

func TestGUIInputElevatedIsDocumentedOnlyOnTheThreeInputTools(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		documented := strings.Contains(tool.Description, proto.ErrElevatedInputUnavailable)
		schema, _ := json.Marshal(tool.InputSchema)
		hasArg := strings.Contains(string(schema), `"elevated"`)
		switch tool.Name {
		case "window_focus", "keyboard_send", "mouse_click":
			if !documented || !hasArg {
				t.Errorf("%s: documents elevated_input_unavailable = %v, has elevated argument = %v, want both", tool.Name, documented, hasArg)
			}
		case "window_list":
			if documented || hasArg {
				t.Errorf("window_list: documents elevated_input_unavailable = %v, has elevated argument = %v, want neither", documented, hasArg)
			}
		}
	}
}

func TestGUIInputBatchFanOutIsOnlyForWindowList(t *testing.T) {
	e := newBatchEnv(t)
	addGUIInputDevice(e, "win")
	out, res := e.batch(map[string]any{"calls": []map[string]any{{"tool": "window_list", "device_ids": []string{"win"}}}})
	if res.IsError || len(out.Results) != 1 || out.Results[0].Status != batchStatusOK {
		t.Fatalf("window_list fan-out = %+v / %+v", out, res)
	}
	out, res = e.batch(map[string]any{"calls": []map[string]any{{"tool": "keyboard_send", "device_ids": []string{"win"}, "arguments": map[string]any{"window": 5, "steps": []any{map[string]any{"text": "a"}}}}}})
	if res.IsError || len(out.Results) != 1 || out.Results[0].Status != batchStatusError || out.Results[0].Error == nil ||
		out.Results[0].Error.Message != `fan-out is only supported for read-only tools and command_exec, not "keyboard_send"` {
		t.Fatalf("keyboard_send fan-out = %+v / %+v", out, res)
	}
}

func TestAuditGUIInputRecordsOnlyDevice(t *testing.T) {
	for _, tool := range guiInputToolNames {
		e := newAuditEnv(t)
		e.addDevice("win")
		args := map[string]any{"device_id": "win", "window": 5, "title": "secret title", "x": 1, "y": 1, "steps": []any{map[string]any{"text": "hunter2"}}}
		res := e.call("ua", tool, args)
		_ = res
		r := e.onlyRecord()
		if r.Tool != tool || r.DeviceID != "win" || r.Command != "" || r.Path != "" || r.PaneID != "" || r.Session != "" {
			t.Errorf("%s: record = %+v, want only tool and device_id", tool, r)
		}
		if strings.Contains(e.raw(), "hunter2") || strings.Contains(e.raw(), "secret title") {
			t.Errorf("%s: the audit log holds typed text or a title: %s", tool, e.raw())
		}
	}
}
