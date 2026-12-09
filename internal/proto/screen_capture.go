package proto

// Bounds and defaults for screen.capture.
const (
	ScreenCaptureDefaultMaxWidth = 1920
	ScreenCaptureMinMaxWidth     = 160
	ScreenCaptureMaxMaxWidth     = 7680
	ScreenCaptureDefaultQuality  = 80
	// MaxScreenCaptureBytes caps the encoded image so one result stays far
	// below MaxRPCMessageBytes.
	MaxScreenCaptureBytes = 4 << 20
)

// Desktop values reported in ScreenCaptureResult.Desktop.
const (
	ScreenDesktopDefault = "default"
	// ScreenDesktopSecure is the Winlogon desktop: lock screen, logon screen
	// or a UAC prompt.
	ScreenDesktopSecure = "secure"
)

// ScreenCaptureParams selects what screen.capture returns. Empty and zero
// fields mean the default; the Agent validates every field.
type ScreenCaptureParams struct {
	// Monitor is "primary" or a decimal index into the monitors ordered by
	// (left, top).
	Monitor  string `json:"monitor,omitempty"`
	MaxWidth int    `json:"max_width,omitempty"`
	// Format is "jpeg" or "png".
	Format string `json:"format,omitempty"`
	// Quality is the JPEG quality, 1 to 100; 0 means the default and is the
	// only value accepted with png.
	Quality int `json:"quality,omitempty"`
}

// ScreenMonitor is one monitor's bounds in physical pixels of the virtual
// desktop.
type ScreenMonitor struct {
	Index   int  `json:"index"`
	Primary bool `json:"primary"`
	Left    int  `json:"left"`
	Top     int  `json:"top"`
	Width   int  `json:"width"`
	Height  int  `json:"height"`
}

// ScreenCaptureResult is the result of screen.capture. Width and Height are
// the returned image, OriginalWidth and OriginalHeight the captured monitor
// before downscaling.
type ScreenCaptureResult struct {
	Format    string `json:"format"`
	MimeType  string `json:"mime_type"`
	Desktop   string `json:"desktop"`
	SessionID uint32 `json:"session_id"`
	// Monitor is the captured monitor; Monitors lists all of them.
	Monitor         ScreenMonitor   `json:"monitor"`
	Monitors        []ScreenMonitor `json:"monitors"`
	DPIScalePercent int             `json:"dpi_scale_percent"`
	OriginalWidth   int             `json:"original_width"`
	OriginalHeight  int             `json:"original_height"`
	Width           int             `json:"width"`
	Height          int             `json:"height"`
	Bytes           int             `json:"bytes"`
	Data            []byte          `json:"data"`
}
