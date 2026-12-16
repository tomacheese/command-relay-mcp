//go:build windows

package agent

import (
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func withInputOnDesktop(t *testing.T, fn func(helperRequest, time.Time) (any, error)) {
	t.Helper()
	old := inputOnDesktop
	inputOnDesktop = fn
	t.Cleanup(func() { inputOnDesktop = old })
}

func neverCapture(screenParams) (proto.ScreenCaptureResult, error) {
	panic("capture must not run for an input request")
}

func TestResidentServesAnInputOperation(t *testing.T) {
	var seen helperRequest
	var seenDeadline time.Time
	withInputOnDesktop(t, func(req helperRequest, deadline time.Time) (any, error) {
		seen, seenDeadline = req, deadline
		return proto.WindowListResult{Foreground: 4, Windows: []proto.Window{{Handle: 4, Title: "t"}}}, nil
	})
	name := startTestServer(t, neverCapture)
	env := roundTrip(t, name, encodeInputRequest(helperOpWindowList, proto.WindowListParams{Title: "t"}))
	if env.Error != nil || string(env.Input) != `{"foreground":4,"windows":[{"handle":4,"pid":0,"process":"","title":"t","rect":{"left":0,"top":0,"width":0,"height":0},"minimized":false,"foreground":false,"elevated":false}]}` {
		t.Fatalf("envelope = %+v input %s", env, env.Input)
	}
	if seen.Op != helperOpWindowList || seen.List.Title != "t" || seen.List.Limit != 100 {
		t.Fatalf("request = %+v", seen)
	}
	if left := time.Until(seenDeadline); left <= 0 || left > proto.InputHelperDeadline {
		t.Fatalf("deadline is %s away, want within %s", left, proto.InputHelperDeadline)
	}
}

func TestResidentReportsInputErrorsWithTheirKind(t *testing.T) {
	withInputOnDesktop(t, func(helperRequest, time.Time) (any, error) {
		return nil, &proto.RPCError{Code: proto.ErrTargetMismatch, Message: "the foreground window is 9, not the target 7: 0 of 1 steps and 0 units were sent"}
	})
	name := startTestServer(t, neverCapture)
	text := "x"
	env := roundTrip(t, name, encodeInputRequest(helperOpKeyboardSend, proto.KeyboardSendParams{Window: 7, Steps: []proto.KeyboardStep{{Text: &text}}}))
	if env.Error == nil || env.Error.Kind != proto.ErrTargetMismatch {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestResidentRejectsAnUnknownOperationWithoutRunningAnything(t *testing.T) {
	withInputOnDesktop(t, func(helperRequest, time.Time) (any, error) {
		t.Error("input ran for an unknown operation")
		return nil, nil
	})
	name := startTestServer(t, neverCapture)
	env := roundTrip(t, name, []byte(`{"op":"shell","params":{}}`+"\n"))
	if env.Error == nil || env.Error.Kind != screenKindInvalidRequest || env.Error.Message != `unknown helper operation "shell"` {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestResidentReadsALargeInputRequest(t *testing.T) {
	var units int
	withInputOnDesktop(t, func(req helperRequest, _ time.Time) (any, error) {
		for _, a := range req.Keyboard.Actions {
			units += len(a.Text)
		}
		return proto.KeyboardSendResult{StepsSent: len(req.Keyboard.Actions), UnitsSent: units}, nil
	})
	name := startTestServer(t, neverCapture)
	text := strings.Repeat("あ", proto.KeyboardMaxTextStepUnits)
	steps := []proto.KeyboardStep{{Text: &text}, {Text: &text}, {Text: &text}, {Text: &text}}
	env := roundTrip(t, name, encodeInputRequest(helperOpKeyboardSend, proto.KeyboardSendParams{Window: 7, Steps: steps}))
	if env.Error != nil || string(env.Input) != `{"steps_sent":4,"units_sent":16384}` {
		t.Fatalf("envelope = %+v input %s", env, env.Input)
	}
}

func TestResidentStillServesLegacyCaptureRequests(t *testing.T) {
	name := startTestServer(t, func(p screenParams) (proto.ScreenCaptureResult, error) { return stubResult(), nil })
	env := roundTrip(t, name, encodeScreenRequest(screenParams{Monitor: "primary", MaxWidth: 800, Format: "png"}))
	if env.Result == nil || env.Error != nil {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestResidentRefusesAnInputOperationWhileAnotherDesktopActionRuns(t *testing.T) {
	withInputOnDesktop(t, func(helperRequest, time.Time) (any, error) {
		t.Error("input ran while the gate was held")
		return nil, nil
	})
	desktopInFlight.Store(true)
	t.Cleanup(func() { desktopInFlight.Store(false) })
	name := startTestServer(t, neverCapture)
	env := roundTrip(t, name, encodeInputRequest(helperOpWindowList, proto.WindowListParams{}))
	if env.Error == nil || env.Error.Kind != proto.ErrInputFailed || env.Error.Message != "the previous desktop action is still running" {
		t.Fatalf("envelope = %+v", env)
	}
}
