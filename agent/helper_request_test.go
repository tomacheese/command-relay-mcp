package agent

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestParseHelperRequestKeepsTheCaptureForm(t *testing.T) {
	p := screenParams{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80}
	got, err := parseHelperRequest(encodeScreenRequest(p))
	if err != nil || got.Op != helperOpCapture || got.Capture != p {
		t.Fatalf("capture request = %+v, %v", got, err)
	}
	_, err = parseHelperRequest([]byte(`{"monitor":"x"}`))
	wantInvalid(t, "bad capture", err, `monitor must be "primary" or a non-negative index, got "x"`)
}

func TestParseHelperRequestInputOps(t *testing.T) {
	text := "hi"
	cases := []struct {
		name string
		line []byte
		want helperRequest
	}{
		{"window list", encodeInputRequest(helperOpWindowList, proto.WindowListParams{Process: "x"}),
			helperRequest{Op: helperOpWindowList, List: proto.WindowListParams{Process: "x", Limit: 100}}},
		{"window focus", encodeInputRequest(helperOpWindowFocus, proto.WindowFocusParams{Window: 7}),
			helperRequest{Op: helperOpWindowFocus, Focus: proto.WindowFocusParams{Window: 7}}},
		{"keyboard", encodeInputRequest(helperOpKeyboardSend, proto.KeyboardSendParams{Window: 7, Steps: []proto.KeyboardStep{{Text: &text}}}),
			helperRequest{Op: helperOpKeyboardSend, Keyboard: keyboardRequest{Window: 7, Actions: []keyAction{{Text: []uint16{'h', 'i'}}}}}},
		{"mouse", encodeInputRequest(helperOpMouseClick, proto.MouseClickParams{Window: 7, X: 3, Y: 4}),
			helperRequest{Op: helperOpMouseClick, Mouse: proto.MouseClickParams{Window: 7, X: 3, Y: 4, Button: "left", Clicks: 1}}},
	}
	for _, c := range cases {
		got, err := parseHelperRequest(c.line)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, %v; want %+v", c.name, got, err, c.want)
		}
	}
}

func TestParseHelperRequestRejects(t *testing.T) {
	cases := []struct{ name, line, msg string }{
		{"unknown op", `{"op":"capture","params":{}}`, `unknown helper operation "capture"`},
		{"unknown field", `{"op":"window_list","params":{},"extra":1}`, `invalid helper request: json: unknown field "extra"`},
		{"unknown param", `{"op":"window_list","params":{"path":"x"}}`, `invalid helper request params: json: unknown field "path"`},
		{"trailing", `{"op":"window_list","params":{}} {}`, "invalid helper request: unexpected data after the JSON document"},
		{"invalid params", `{"op":"mouse_click","params":{"window":3,"clicks":5}}`, "clicks must be 1 or 2, got 5"},
		{"oversize", `{"op":"keyboard_send","params":"` + strings.Repeat("a", proto.InputRequestMaxBytes) + `"}`, "helper request is 131106 bytes, above the 131072 byte limit"},
	}
	for _, c := range cases {
		got, err := parseHelperRequest([]byte(c.line))
		wantInvalid(t, c.name, err, c.msg)
		if !reflect.DeepEqual(got, helperRequest{}) {
			t.Errorf("%s: returned %+v with an error", c.name, got)
		}
	}
}

func TestInputEnvelopeRoundTrip(t *testing.T) {
	env := inputEnvelope(proto.KeyboardSendResult{StepsSent: 2, UnitsSent: 5}, nil)
	raw, _ := json.Marshal(env)
	got, err := decodeInputHelperOutput(raw)
	if err != nil || string(got) != `{"steps_sent":2,"units_sent":5}` {
		t.Fatalf("decoded = %s, %v", got, err)
	}
}

func TestInputErrorsCrossTheEnvelope(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
		msg  string
	}{
		{"mismatch", &proto.RPCError{Code: proto.ErrTargetMismatch, Message: "after 2 steps"}, proto.ErrTargetMismatch, "after 2 steps"},
		{"not found", &proto.RPCError{Code: proto.ErrWindowNotFound, Message: "gone"}, proto.ErrWindowNotFound, "gone"},
		{"timeout", &proto.RPCError{Code: proto.ErrTimeout, Message: "sent 16 units"}, proto.ErrTimeout, "sent 16 units"},
		{"invalid", &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "bad"}, proto.ErrInvalidRequest, "bad"},
		{"plain error", errors.New("SendInput: Access is denied."), proto.ErrInputFailed, "SendInput: Access is denied."},
		{"secure", errSecureDesktopActive, proto.ErrSecureDesktopActive, "the secure desktop (lock screen, logon screen, UAC prompt) is active: nothing was sent"},
	}
	for _, c := range cases {
		raw, _ := json.Marshal(inputEnvelope(nil, c.err))
		_, err := decodeInputHelperOutput(raw)
		var rpc *proto.RPCError
		if !errors.As(err, &rpc) || rpc.Code != c.code || rpc.Message != c.msg {
			t.Errorf("%s: err = %v, want %s %q", c.name, err, c.code, c.msg)
		}
	}
}

func TestDecodeInputHelperOutputRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"not json": `x`,
		"neither":  `{}`,
		"both":     `{"input":{},"error":{"kind":"input_failed","message":"m"}}`,
		"capture":  `{"result":{"format":"png"}}`,
	}
	for name, out := range cases {
		_, err := decodeInputHelperOutput([]byte(out))
		var rpc *proto.RPCError
		if !errors.As(err, &rpc) || rpc.Code != proto.ErrInputFailed {
			t.Errorf("%s: err = %v, want input_failed", name, err)
		}
	}
	_, err := decodeInputHelperOutput([]byte(`{"error":{"kind":"weird","message":"m"}}`))
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Message != `the input helper reported unknown error kind "weird": m` {
		t.Errorf("unknown kind: err = %v", err)
	}
}

func TestScreenHelperErrorForKeepsInputKinds(t *testing.T) {
	got := screenHelperErrorFor(&proto.RPCError{Code: proto.ErrFocusFailed, Message: "m"})
	if want := (screenHelperError{Kind: "focus_failed", Message: "m"}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
