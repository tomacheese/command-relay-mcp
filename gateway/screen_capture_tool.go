package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ScreenCaptureToolParams are the screen_capture arguments. Quality is a
// pointer so an explicit value, even 0, can be told from an absent one.
type ScreenCaptureToolParams struct {
	DeviceID string `json:"device_id"`
	Monitor  string `json:"monitor,omitempty"`
	MaxWidth int    `json:"max_width,omitempty"`
	Format   string `json:"format,omitempty"`
	Quality  *int   `json:"quality,omitempty"`
}

// ScreenCaptureToolResult is the structured content of screen_capture: the
// Agent result without the image, which travels as an image content block.
type ScreenCaptureToolResult struct {
	Format          string                `json:"format"`
	MimeType        string                `json:"mime_type"`
	Desktop         string                `json:"desktop"`
	SessionID       uint32                `json:"session_id"`
	Monitor         proto.ScreenMonitor   `json:"monitor"`
	Monitors        []proto.ScreenMonitor `json:"monitors"`
	DPIScalePercent int                   `json:"dpi_scale_percent"`
	OriginalWidth   int                   `json:"original_width"`
	OriginalHeight  int                   `json:"original_height"`
	Width           int                   `json:"width"`
	Height          int                   `json:"height"`
	Bytes           int                   `json:"bytes"`
}

func invalidScreenArg(format string, args ...any) error {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// screenCaptureParams validates in before any device call and converts it to
// the Agent params; the Agent validates again.
func screenCaptureParams(in ScreenCaptureToolParams) (proto.ScreenCaptureParams, error) {
	if in.Monitor != "" && in.Monitor != "primary" {
		if n, err := strconv.Atoi(in.Monitor); err != nil || n < 0 || strconv.Itoa(n) != in.Monitor {
			return proto.ScreenCaptureParams{}, invalidScreenArg("monitor must be \"primary\" or a non-negative index, got %q", in.Monitor)
		}
	}
	if in.MaxWidth != 0 && (in.MaxWidth < proto.ScreenCaptureMinMaxWidth || in.MaxWidth > proto.ScreenCaptureMaxMaxWidth) {
		return proto.ScreenCaptureParams{}, invalidScreenArg("max_width must be %d to %d, got %d", proto.ScreenCaptureMinMaxWidth, proto.ScreenCaptureMaxMaxWidth, in.MaxWidth)
	}
	if in.Format != "" && in.Format != "jpeg" && in.Format != "png" {
		return proto.ScreenCaptureParams{}, invalidScreenArg("format must be \"jpeg\" or \"png\", got %q", in.Format)
	}
	params := proto.ScreenCaptureParams{Monitor: in.Monitor, MaxWidth: in.MaxWidth, Format: in.Format}
	if in.Quality != nil {
		if *in.Quality < 1 || *in.Quality > 100 {
			return proto.ScreenCaptureParams{}, invalidScreenArg("quality must be 1 to 100, got %d", *in.Quality)
		}
		if in.Format == "png" {
			return proto.ScreenCaptureParams{}, invalidScreenArg("quality applies to jpeg only, got %d with png", *in.Quality)
		}
		params.Quality = *in.Quality
	}
	return params, nil
}

func registerScreenCaptureTool(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "screen_capture",
		Description: "Take a screenshot of one monitor of a Windows device's interactive desktop. The image is returned as an image content block and the metadata as structured content. " +
			"monitor is primary (default) or a 0-based index; monitors are ordered by their left edge, then top edge, and the result's monitors list shows every monitor's bounds in physical pixels. " +
			"max_width (160 to 7680, default 1920) downscales the image, keeping the aspect ratio, and never upscales; original_width and original_height are the captured monitor's physical size. " +
			"format is jpeg (default; quality 1 to 100, default 80) or png (quality not allowed). The encoded image is limited to 4 MiB, above that the call fails with screenshot_too_large: lower max_width or use jpeg. " +
			"desktop says which desktop was captured: default is the user's normal desktop; secure is the Winlogon desktop, which is shown for the lock screen, the logon screen (nobody logged on) and UAC prompts, and can show credential dialogs and account names. " +
			"A Windows Agent that runs as LocalSystem also captures the secure desktop. A Windows Agent that runs as a user account captures the normal desktop only, through a helper that stays resident in the logged-on session (registered at logon by install --account user). " +
			"Errors: no_interactive_session when the machine has no console session or nobody is logged on to it, secure_desktop_active when a user-account Agent is asked while the lock screen or a UAC prompt is showing, capture_helper_unavailable when a user-account Agent's resident helper is not running in the console session (not registered, not started since logon, or another account is logged on), capture_failed with the cause, timeout after 20 seconds, unsupported on Linux Agents (devices_list shows tools.screen_capture.supported per device: true for both Windows modes, with the normal-desktop-only limitation as its reason for a user-account Agent, and false with a reinstall reason for a user-account Agent whose helper was never registered, which answers capture_helper_unavailable). " +
			"Read-only: it never sends input, moves windows or changes the desktop, and nothing is stored on the device. It is not an access-control boundary, and the audit log records only the device. " +
			"batch_call returns only the metadata for this tool, without the image: call it directly. " +
			"An Agent that predates this tool answers invalid_request: unknown method: screen.capture.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ScreenCaptureToolParams) (*mcp.CallToolResult, ScreenCaptureToolResult, error) {
		params, err := screenCaptureParams(in)
		if err != nil {
			return nil, ScreenCaptureToolResult{}, err
		}
		raw, err := deviceCall(ctx, reg, in.DeviceID, proto.MethodScreenCapture, params)
		if err != nil {
			return nil, ScreenCaptureToolResult{}, err
		}
		var res proto.ScreenCaptureResult
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, ScreenCaptureToolResult{}, err
		}
		out := ScreenCaptureToolResult{
			Format: res.Format, MimeType: res.MimeType, Desktop: res.Desktop, SessionID: res.SessionID,
			Monitor: res.Monitor, Monitors: res.Monitors, DPIScalePercent: res.DPIScalePercent,
			OriginalWidth: res.OriginalWidth, OriginalHeight: res.OriginalHeight, Width: res.Width, Height: res.Height, Bytes: res.Bytes,
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: res.Data, MIMEType: res.MimeType}}}, out, nil
	})
}
