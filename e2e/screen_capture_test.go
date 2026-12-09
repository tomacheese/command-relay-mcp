package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"testing"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeScreenCapture stands in for the Windows-only capture: the real handler
// answers unsupported on a Linux test host.
func fakeScreenCapture(_ context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var params proto.ScreenCaptureParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 4))
	for x := 0; x < 8; x++ {
		img.Set(x, 0, color.RGBA{R: uint8(x * 30), A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	return proto.ScreenCaptureResult{
		Format: "png", MimeType: "image/png", Desktop: proto.ScreenDesktopDefault, SessionID: 1,
		Monitor:         proto.ScreenMonitor{Index: 0, Primary: true, Width: 8, Height: 4},
		Monitors:        []proto.ScreenMonitor{{Index: 0, Primary: true, Width: 8, Height: 4}},
		DPIScalePercent: 100, OriginalWidth: 8, OriginalHeight: 4, Width: 8, Height: 4, Bytes: buf.Len(), Data: buf.Bytes(),
	}, nil
}

func TestE2E_ScreenCapture(t *testing.T) {
	h := newHarness(t)
	res, err := h.mcpClient.CallTool(context.Background(), &mcp.CallToolParams{Name: "screen_capture", Arguments: map[string]any{"device_id": "e2e-device", "format": "png"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}
	var decoded image.Image
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			if ic.MIMEType != "image/png" {
				t.Fatalf("MIME type = %q, want image/png", ic.MIMEType)
			}
			if decoded, err = png.Decode(bytes.NewReader(ic.Data)); err != nil {
				t.Fatalf("decode image: %v", err)
			}
		}
	}
	if decoded == nil {
		t.Fatalf("no image content in %+v", res.Content)
	}
	if b := decoded.Bounds(); b.Dx() != 8 || b.Dy() != 4 {
		t.Fatalf("image size = %v, want 8x4", b)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["desktop"] != "default" || meta["width"] != float64(8) || meta["original_height"] != float64(4) {
		t.Fatalf("metadata = %s", raw)
	}
	if _, has := meta["data"]; has {
		t.Fatalf("structured content repeats the image: %s", raw)
	}

	msg := h.callToolExpectError(t, "screen_capture", map[string]any{"device_id": "e2e-device", "max_width": 10})
	if want := "invalid_request: max_width must be 160 to 7680, got 10"; msg != want {
		t.Fatalf("error = %q, want %q", msg, want)
	}
}
