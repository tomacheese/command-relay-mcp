package gateway

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func screenCaptureFixture() proto.ScreenCaptureResult {
	return proto.ScreenCaptureResult{
		Format: "jpeg", MimeType: "image/jpeg", Desktop: "default", SessionID: 1,
		Monitor:         proto.ScreenMonitor{Index: 1, Primary: true, Left: 0, Top: 0, Width: 2560, Height: 1440},
		Monitors:        []proto.ScreenMonitor{{Index: 0, Left: -1920, Width: 1920, Height: 1080}, {Index: 1, Primary: true, Width: 2560, Height: 1440}},
		DPIScalePercent: 150, OriginalWidth: 2560, OriginalHeight: 1440, Width: 1920, Height: 1080, Bytes: 4,
		Data: []byte{0xff, 0xd8, 0xff, 0xd9},
	}
}

func addScreenDevice(e *batchEnv, id string) (gotParams *string, calls *int) {
	var mu sync.Mutex
	params, n := "", 0
	e.addDevice(id, func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		if req.Method != proto.MethodScreenCapture {
			return nil, nil, false
		}
		mu.Lock()
		params, n = string(req.Params), n+1
		mu.Unlock()
		raw, err := json.Marshal(screenCaptureFixture())
		if err != nil {
			panic(err)
		}
		return raw, nil, true
	})
	return &params, &n
}

func TestScreenCaptureToolIsReadOnly(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "screen_capture" {
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Errorf("screen_capture annotations = %+v, want ReadOnlyHint", tool.Annotations)
			}
			return
		}
	}
	t.Fatal("screen_capture is not listed")
}

func TestScreenCaptureToolReturnsImageAndMetadata(t *testing.T) {
	e := newBatchEnv(t)
	gotParams, _ := addScreenDevice(e, "win")
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "screen_capture", Arguments: map[string]any{
		"device_id": "win", "monitor": "1", "max_width": 1280, "format": "jpeg", "quality": 70,
	}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", errorText(t, res))
	}
	if want := `{"monitor":"1","max_width":1280,"format":"jpeg","quality":70}`; *gotParams != want {
		t.Errorf("Agent params = %s, want %s", *gotParams, want)
	}

	var images int
	for _, c := range res.Content {
		img, ok := c.(*mcp.ImageContent)
		if !ok {
			continue
		}
		images++
		if !bytes.Equal(img.Data, screenCaptureFixture().Data) || img.MIMEType != "image/jpeg" {
			t.Errorf("image = %x %q, want the fixture bytes as image/jpeg", img.Data, img.MIMEType)
		}
	}
	if images != 1 {
		t.Fatalf("content has %d image blocks, want 1: %+v", images, res.Content)
	}

	structured, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(structured, &generic); err != nil {
		t.Fatal(err)
	}
	if _, has := generic["data"]; has {
		t.Errorf("structured content repeats the image bytes: %s", structured)
	}
	var got ScreenCaptureToolResult
	if err := unmarshalStructured(res.StructuredContent, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	fx := screenCaptureFixture()
	want := ScreenCaptureToolResult{
		Format: fx.Format, MimeType: fx.MimeType, Desktop: fx.Desktop, SessionID: fx.SessionID,
		Monitor: fx.Monitor, Monitors: fx.Monitors, DPIScalePercent: 150,
		OriginalWidth: 2560, OriginalHeight: 1440, Width: 1920, Height: 1080, Bytes: 4,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("metadata = %+v, want %+v", got, want)
	}
}

func TestScreenCaptureToolOmitsDefaultsFromAgentParams(t *testing.T) {
	e := newBatchEnv(t)
	gotParams, _ := addScreenDevice(e, "win")
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "screen_capture", Arguments: map[string]any{"device_id": "win", "format": "png"}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v %+v", err, res)
	}
	if want := `{"format":"png"}`; *gotParams != want {
		t.Errorf("Agent params = %s, want %s", *gotParams, want)
	}
}

func TestScreenCaptureToolRejectsBadArgumentsBeforeTheDeviceCall(t *testing.T) {
	e := newBatchEnv(t)
	_, calls := addScreenDevice(e, "win")
	cases := []struct {
		name string
		args map[string]any
		msg  string
	}{
		{"quality zero", map[string]any{"quality": 0}, "quality must be 1 to 100, got 0"},
		{"quality high", map[string]any{"quality": 101}, "quality must be 1 to 100, got 101"},
		{"quality with png", map[string]any{"format": "png", "quality": 80}, "quality applies to jpeg only, got 80 with png"},
		{"format", map[string]any{"format": "gif"}, `format must be "jpeg" or "png", got "gif"`},
		{"monitor", map[string]any{"monitor": "second"}, `monitor must be "primary" or a non-negative index, got "second"`},
		{"width low", map[string]any{"max_width": 100}, "max_width must be 160 to 7680, got 100"},
		{"width high", map[string]any{"max_width": 9000}, "max_width must be 160 to 7680, got 9000"},
	}
	for _, c := range cases {
		c.args["device_id"] = "win"
		res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "screen_capture", Arguments: c.args})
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

func TestScreenCaptureToolSurfacesAgentError(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("win", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session to capture"}, true
	})
	res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "screen_capture", Arguments: map[string]any{"device_id": "win"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if want := "no_interactive_session: the machine has no console session to capture"; errorText(t, res) != want {
		t.Fatalf("error = %q, want %q", errorText(t, res), want)
	}
}

func TestScreenCaptureToolSurfacesUserAccountErrors(t *testing.T) {
	for _, code := range []string{proto.ErrSecureDesktopActive, proto.ErrCaptureHelperUnavailable} {
		e := newBatchEnv(t)
		e.addDevice("win", func(deviceID string, req proto.Request) (json.RawMessage, *proto.RPCError, bool) {
			return nil, &proto.RPCError{Code: code, Message: "reason"}, true
		})
		res, err := e.session.CallTool(e.ctx, &mcp.CallToolParams{Name: "screen_capture", Arguments: map[string]any{"device_id": "win"}})
		if err != nil {
			t.Fatalf("CallTool: %v", err)
		}
		if want := code + ": reason"; errorText(t, res) != want {
			t.Errorf("error = %q, want %q", errorText(t, res), want)
		}
	}
}

func TestScreenCaptureToolDescriptionNamesEveryErrorCode(t *testing.T) {
	e := newBatchEnv(t)
	tools, err := e.session.ListTools(e.ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "screen_capture" {
			continue
		}
		for _, code := range []string{proto.ErrNoInteractiveSession, proto.ErrSecureDesktopActive, proto.ErrCaptureHelperUnavailable, proto.ErrCaptureFailed, proto.ErrScreenshotTooLarge} {
			if !strings.Contains(tool.Description, code) {
				t.Errorf("screen_capture description does not mention %q", code)
			}
		}
		return
	}
	t.Fatal("screen_capture is not listed")
}

func TestScreenCaptureThroughBatchCallReturnsMetadataWithoutImage(t *testing.T) {
	e := newBatchEnv(t)
	addScreenDevice(e, "win")
	out, res := e.batch(map[string]any{"calls": []map[string]any{{"tool": "screen_capture", "arguments": map[string]any{"device_id": "win"}}}})
	if res.IsError || len(out.Results) != 1 || out.Results[0].Status != batchStatusOK {
		t.Fatalf("batch result = %+v / %+v", out, res)
	}
	raw, err := json.Marshal(out.Results[0].Result)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"data"`) {
		t.Errorf("batch item carries image bytes: %s", raw)
	}
	var got ScreenCaptureToolResult
	if err := unmarshalStructured(out.Results[0].Result, &got); err != nil || got.Width != 1920 || got.Desktop != "default" {
		t.Fatalf("batch metadata = %+v err %v", got, err)
	}
}

func TestAuditScreenCaptureRecordsOnlyDevice(t *testing.T) {
	e := newAuditEnv(t)
	e.addDevice("win")
	res := e.call("ua", "screen_capture", map[string]any{"device_id": "win", "monitor": "2", "format": "png"})
	if res["isError"] == true {
		t.Fatalf("screen_capture failed: %v", res)
	}
	r := e.onlyRecord()
	if r.Tool != "screen_capture" || r.DeviceID != "win" || r.Command != "" || r.Path != "" || r.PaneID != "" || r.Session != "" {
		t.Errorf("record = %+v, want only tool and device_id", r)
	}
}
