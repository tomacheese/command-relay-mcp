package proto

import "time"

// Bounds for the window and input methods.
const (
	WindowListDefaultLimit = 100
	WindowListMaxLimit     = 200
	// WindowFilterMaxBytes bounds the process and title filters.
	WindowFilterMaxBytes = 256
	// WindowTitleMaxBytes cuts a window title in a result.
	WindowTitleMaxBytes = 512

	KeyboardMaxSteps          = 64
	KeyboardMaxTextStepUnits  = 4096
	KeyboardMaxTotalTextUnits = 16384
	// InputTextChunkUnits is how many UTF-16 units are sent between two
	// foreground checks, which is also the residual misdelivery window.
	InputTextChunkUnits = 16

	// InputRequestMaxBytes bounds one helper request line: 16384 text units
	// escaped as \uXXXX need about 98 KB.
	InputRequestMaxBytes = 128 << 10

	// InputOperationTimeout bounds one input call on the Agent side.
	InputOperationTimeout = 20 * time.Second
	// InputHelperDeadline is shorter so the helper always stops typing before
	// the Agent gives up on it.
	InputHelperDeadline = 18 * time.Second
)

// Mouse buttons accepted by mouse.click.
const (
	MouseButtonLeft   = "left"
	MouseButtonRight  = "right"
	MouseButtonMiddle = "middle"
)

// WindowRect is a window's bounds in physical pixels of the virtual desktop.
type WindowRect struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Window is one visible top-level window.
type Window struct {
	Handle     uint64     `json:"handle"`
	PID        uint32     `json:"pid"`
	Process    string     `json:"process"`
	Title      string     `json:"title"`
	Rect       WindowRect `json:"rect"`
	Minimized  bool       `json:"minimized"`
	Foreground bool       `json:"foreground"`
	// Elevated is true when the window's process runs at a higher integrity
	// level than the helper, so input to it would be dropped.
	Elevated bool `json:"elevated"`
}

// WindowListParams selects windows by plain case-insensitive substrings.
type WindowListParams struct {
	Process string `json:"process,omitempty"`
	Title   string `json:"title,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

// WindowListResult lists windows; Foreground is the foreground window's
// handle or 0 when it is not in Windows.
type WindowListResult struct {
	Foreground uint64   `json:"foreground"`
	Windows    []Window `json:"windows"`
}

// WindowFocusParams names the target by Window, or by filters that must match
// exactly one window.
type WindowFocusParams struct {
	Window  uint64 `json:"window,omitempty"`
	Process string `json:"process,omitempty"`
	Title   string `json:"title,omitempty"`
	// Elevated sends the request through the optional elevated input component
	// instead of the Agent's normal helper.
	Elevated bool `json:"elevated,omitempty"`
}

// KeyboardStep is either typed text or one key chord; exactly one is set.
type KeyboardStep struct {
	Text *string `json:"text,omitempty"`
	Key  *string `json:"key,omitempty"`
}

type KeyboardSendParams struct {
	Window uint64         `json:"window"`
	Steps  []KeyboardStep `json:"steps"`
	// Elevated sends the request through the optional elevated input component.
	Elevated bool `json:"elevated,omitempty"`
}

type KeyboardSendResult struct {
	StepsSent int `json:"steps_sent"`
	UnitsSent int `json:"units_sent"`
}

// MouseClickParams clicks at (X, Y) in physical pixels relative to the target
// window's top-left corner.
type MouseClickParams struct {
	Window uint64 `json:"window"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Button string `json:"button,omitempty"`
	Clicks int    `json:"clicks,omitempty"`
	// Elevated sends the request through the optional elevated input component.
	Elevated bool `json:"elevated,omitempty"`
}

type MouseClickResult struct {
	X       int `json:"x"`
	Y       int `json:"y"`
	ScreenX int `json:"screen_x"`
	ScreenY int `json:"screen_y"`
}
