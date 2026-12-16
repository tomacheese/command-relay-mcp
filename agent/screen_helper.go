package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"command-relay-mcp/internal/proto"
)

// ScreenHelperArg is the hidden first argument that makes the Agent binary
// capture one screenshot, print a screenHelperEnvelope to stdout and exit.
const ScreenHelperArg = "--screen-capture-helper"

// Capture stages. The user stage runs with the logged-on user's token and
// captures the normal desktop; the system stage runs with a SYSTEM token and
// captures whatever desktop receives input, normally the secure one.
const (
	screenStageUser   = "user"
	screenStageSystem = "system"
	// screenStageResident only labels the log line of a call served by the
	// resident helper, which captures with the user stage.
	screenStageResident = "user-resident"
)

// Helper error kinds in screenHelperError.Kind.
const (
	screenKindSecureDesktopActive = "secure_desktop_active"
	screenKindInvalidRequest      = "invalid_request"
	screenKindTooLarge            = "screenshot_too_large"
	screenKindCaptureFailed       = "capture_failed"
)

// errSecureDesktopActive tells the launcher that the user-token helper was
// denied the input desktop, so the secure desktop is showing.
var errSecureDesktopActive = errors.New("the secure desktop is active")

// screenHelperEnvelope is the single JSON document the helper writes.
type screenHelperEnvelope struct {
	Result *proto.ScreenCaptureResult `json:"result,omitempty"`
	// Input is the JSON result of a window or input operation.
	Input json.RawMessage    `json:"input,omitempty"`
	Error *screenHelperError `json:"error,omitempty"`
}

type screenHelperError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func screenHelperArgs(p screenParams, stage string) []string {
	return []string{
		ScreenHelperArg, "--stage", stage, "--monitor", p.Monitor,
		"--max-width", strconv.Itoa(p.MaxWidth), "--format", p.Format, "--quality", strconv.Itoa(p.Quality),
	}
}

// parseScreenHelperArgs reads what screenHelperArgs wrote, including the
// leading ScreenHelperArg.
func parseScreenHelperArgs(args []string) (screenParams, string, error) {
	if len(args) != 11 || args[0] != ScreenHelperArg {
		return screenParams{}, "", fmt.Errorf("unexpected screen helper arguments %q", args)
	}
	values := map[string]string{}
	for i := 1; i < len(args); i += 2 {
		values[args[i]] = args[i+1]
	}
	width, errW := strconv.Atoi(values["--max-width"])
	quality, errQ := strconv.Atoi(values["--quality"])
	if errW != nil || errQ != nil {
		return screenParams{}, "", fmt.Errorf("screen helper arguments have a non-numeric width or quality: %q", args)
	}
	stage := values["--stage"]
	if stage != screenStageUser && stage != screenStageSystem {
		return screenParams{}, "", fmt.Errorf("unknown screen helper stage %q", stage)
	}
	p := screenParams{Monitor: values["--monitor"], MaxWidth: width, Format: values["--format"], Quality: quality}
	if _, rpcErr := normalizeScreenParams(proto.ScreenCaptureParams{Monitor: p.Monitor, MaxWidth: p.MaxWidth, Format: p.Format, Quality: p.Quality}); rpcErr != nil {
		return screenParams{}, "", errors.New(rpcErr.Message)
	}
	return p, stage, nil
}

// decodeScreenHelperOutput turns the helper's stdout into a result or an
// error: errSecureDesktopActive, a *proto.RPCError, or a capture_failed
// error when the output is empty or malformed.
func decodeScreenHelperOutput(out []byte) (proto.ScreenCaptureResult, error) {
	var env screenHelperEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "the capture helper wrote output that is not valid JSON: " + err.Error()}
	}
	switch {
	case env.Result != nil && env.Error == nil:
		return *env.Result, nil
	case env.Error != nil && env.Result == nil:
		return proto.ScreenCaptureResult{}, mapScreenHelperError(*env.Error)
	default:
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrCaptureFailed, Message: "the capture helper output has neither or both of result and error"}
	}
}

func mapScreenHelperError(e screenHelperError) error {
	switch e.Kind {
	case screenKindSecureDesktopActive:
		return errSecureDesktopActive
	case screenKindInvalidRequest:
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: e.Message}
	case screenKindTooLarge:
		return &proto.RPCError{Code: proto.ErrScreenshotTooLarge, Message: e.Message}
	case screenKindCaptureFailed:
		return &proto.RPCError{Code: proto.ErrCaptureFailed, Message: e.Message}
	default:
		return &proto.RPCError{Code: proto.ErrCaptureFailed, Message: fmt.Sprintf("the capture helper reported unknown error kind %q: %s", e.Kind, e.Message)}
	}
}

// screenHelperErrorFor classifies an error from the capture steps for the
// envelope.
func screenHelperErrorFor(err error) screenHelperError {
	var rpc *proto.RPCError
	if errors.As(err, &rpc) {
		if inputErrorKinds[rpc.Code] {
			return screenHelperError{Kind: rpc.Code, Message: rpc.Message}
		}
		switch rpc.Code {
		case proto.ErrInvalidRequest:
			return screenHelperError{Kind: screenKindInvalidRequest, Message: rpc.Message}
		case proto.ErrScreenshotTooLarge:
			return screenHelperError{Kind: screenKindTooLarge, Message: rpc.Message}
		}
		return screenHelperError{Kind: screenKindCaptureFailed, Message: rpc.Message}
	}
	if errors.Is(err, errSecureDesktopActive) {
		return screenHelperError{Kind: screenKindSecureDesktopActive, Message: err.Error()}
	}
	return screenHelperError{Kind: screenKindCaptureFailed, Message: err.Error()}
}
