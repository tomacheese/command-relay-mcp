package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type WindowListToolParams struct {
	DeviceID string `json:"device_id"`
	Process  string `json:"process,omitempty"`
	Title    string `json:"title,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

type WindowFocusToolParams struct {
	DeviceID string `json:"device_id"`
	Window   uint64 `json:"window,omitempty"`
	Process  string `json:"process,omitempty"`
	Title    string `json:"title,omitempty"`
	Elevated bool   `json:"elevated,omitempty"`
}

type KeyboardSendToolParams struct {
	DeviceID string               `json:"device_id"`
	Window   uint64               `json:"window"`
	Steps    []proto.KeyboardStep `json:"steps"`
	Elevated bool                 `json:"elevated,omitempty"`
}

type MouseClickToolParams struct {
	DeviceID string `json:"device_id"`
	Window   uint64 `json:"window"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	Button   string `json:"button,omitempty"`
	Clicks   int    `json:"clicks,omitempty"`
	Elevated bool   `json:"elevated,omitempty"`
}

const guiInputCommonNote = "Windows Agents only, in both install modes (LocalSystem and user account); a Linux Agent returns unsupported, and devices_list shows tools.<name>.supported per device. " +
	"Errors: no_interactive_session when the machine has no console session or nobody is logged on, secure_desktop_active while the lock screen, logon screen or a UAC prompt has the input (nothing is done), " +
	"capture_helper_unavailable when a user-account Agent's resident helper is not running in the console session, timeout after 20 seconds, input_failed with the cause for any other failure. " +
	"Not an access-control boundary: command_exec is already unrestricted, and the audit log records only the device (typed text, handles, titles and coordinates are not recorded). " +
	"An Agent that predates these tools answers invalid_request: unknown method."

// elevatedNote describes the elevated argument shared by the three tools that
// can take it.
const elevatedNote = "elevated (default false) sends the request through the optional elevated input component of a user-account Windows Agent, a separate LocalSystem service an administrator installs with `install-elevated-input`, so input can reach windows above medium integrity such as credential dialogs (for example a passkey picker) on the default desktop. " +
	"Without the component, or on a LocalSystem Agent, elevated fails with elevated_input_unavailable (nothing is sent; devices_list shows capabilities.probes.elevated_input). The same safety rules apply, and the secure desktop stays out of scope. "

// callGUIInput forwards validated arguments to one Agent method and decodes
// its result into Out.
func callGUIInput[Out any](ctx context.Context, reg *Registry, deviceID, method string, params any) (*mcp.CallToolResult, Out, error) {
	var out Out
	raw, err := deviceCall(ctx, reg, deviceID, method, params)
	if err != nil {
		return nil, out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, out, err
	}
	return nil, out, nil
}

func registerGUIInputTools(server *mcp.Server, reg *Registry) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "window_list",
		Description: "List the visible top-level windows of a Windows device's interactive desktop, to find the handle that window_focus, keyboard_send and mouse_click take. " +
			"Each window has handle, pid, process (executable name), title (cut to 512 bytes), rect (left, top, width, height in physical pixels, the visible frame), minimized, foreground and elevated (its process runs at a higher integrity level than the Agent's helper, so input to it is refused with target_elevated). " +
			"The result's foreground is the handle of the window that has the focus, or 0. Cloaked windows and windows without a title are left out. " +
			"process and title are case-insensitive substrings (at most 256 bytes each); limit is 1 to 200 (default 100). " +
			"Read-only; titles can reveal private data. " + guiInputCommonNote,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WindowListToolParams) (*mcp.CallToolResult, proto.WindowListResult, error) {
		params := proto.WindowListParams{Process: in.Process, Title: in.Title, Limit: in.Limit}
		if err := agent.ValidateWindowListParams(params); err != nil {
			return nil, proto.WindowListResult{}, err
		}
		return callGUIInput[proto.WindowListResult](ctx, reg, in.DeviceID, proto.MethodWindowList, params)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "window_focus",
		Description: "Bring one window to the foreground and confirm it got there, restoring it first when it is minimized. " +
			"Name the window by window (a handle from window_list) or by process and/or title substrings, which must match exactly one window: several matches fail with ambiguous_window and none with window_not_found, and the Agent never picks one. " +
			"Success is decided by re-reading the foreground window, not by the focus call: if Windows refuses the change (for example the foreground lock) the call fails with focus_failed. " +
			"Returns the focused window as window_list shows it. keyboard_send and mouse_click never focus a window themselves: call this first. " + elevatedNote + guiInputCommonNote,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WindowFocusToolParams) (*mcp.CallToolResult, proto.Window, error) {
		params := proto.WindowFocusParams{Window: in.Window, Process: in.Process, Title: in.Title, Elevated: in.Elevated}
		if err := agent.ValidateWindowFocusParams(params); err != nil {
			return nil, proto.Window{}, err
		}
		return callGUIInput[proto.Window](ctx, reg, in.DeviceID, proto.MethodWindowFocus, params)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "keyboard_send",
		Description: "Type into one window, identified by its handle from window_list. " +
			"steps run in order, and each step has exactly one of text (typed literally, any Unicode, newlines included) or key (a chord such as Enter, Tab, Escape, Backspace, F5, Ctrl+A, Ctrl+Shift+Tab, Alt+F4, Win+D: modifiers Ctrl, Alt, Shift, Win joined by + with exactly one key from letters, digits, F1 to F12, arrows, Home, End, PageUp, PageDown, Insert, Delete, Backspace, Enter, Tab, Escape, Space). An unknown key name fails with invalid_request; it is never typed as text. " +
			"At most 64 steps, 4096 UTF-16 units per text step and 16384 in total. " +
			"Misdelivery guard: immediately before every text chunk (16 units) and every chord the Agent checks that the target is the foreground window; if not, it stops and fails with target_mismatch, whose message says how many steps and units were already sent, and a pressed modifier is always released. " +
			"Nothing is sent to a window that does not exist (window_not_found) or that runs at a higher integrity level than the Agent's helper (target_elevated). The call never focuses the window itself. " +
			"Returns steps_sent and units_sent. A lost connection reports execution_unknown: check the window (screen_capture) before repeating. " + elevatedNote + guiInputCommonNote,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in KeyboardSendToolParams) (*mcp.CallToolResult, proto.KeyboardSendResult, error) {
		params := proto.KeyboardSendParams{Window: in.Window, Steps: in.Steps, Elevated: in.Elevated}
		if err := agent.ValidateKeyboardSendParams(params); err != nil {
			return nil, proto.KeyboardSendResult{}, err
		}
		return callGUIInput[proto.KeyboardSendResult](ctx, reg, in.DeviceID, proto.MethodKeyboardSend, params)
	})

	mcp.AddTool(server, &mcp.Tool{
		Name: "mouse_click",
		Description: "Move the pointer to a point inside one window and click. window is a handle from window_list; x and y are physical pixels from the top-left corner of the window's visible frame (its rect in window_list), and must lie inside it (invalid_request otherwise). " +
			"button is left (default), right or middle; clicks is 1 (default) or 2. " +
			"Misdelivery guard: the Agent clicks only if the target is the foreground window and the top-level window under the point is the target, otherwise it clicks nothing and fails with target_mismatch. " +
			"window_not_found and target_elevated apply as for keyboard_send, and the call never focuses the window itself. Returns the point and the absolute screen point that was clicked. A lost connection reports execution_unknown. " + elevatedNote + guiInputCommonNote,
	}, func(ctx context.Context, req *mcp.CallToolRequest, in MouseClickToolParams) (*mcp.CallToolResult, proto.MouseClickResult, error) {
		params := proto.MouseClickParams{Window: in.Window, X: in.X, Y: in.Y, Button: in.Button, Clicks: in.Clicks, Elevated: in.Elevated}
		if err := agent.ValidateMouseClickParams(params); err != nil {
			return nil, proto.MouseClickResult{}, err
		}
		return callGUIInput[proto.MouseClickResult](ctx, reg, in.DeviceID, proto.MethodMouseClick, params)
	})
}
