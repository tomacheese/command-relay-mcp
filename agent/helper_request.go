package agent

import (
	"bytes"
	"encoding/json"
	"fmt"

	"command-relay-mcp/internal/proto"
)

// Operations a helper serves besides screen capture.
const (
	helperOpCapture      = "capture"
	helperOpWindowList   = "window_list"
	helperOpWindowFocus  = "window_focus"
	helperOpKeyboardSend = "keyboard_send"
	helperOpMouseClick   = "mouse_click"
)

type keyboardRequest struct {
	Window  uint64
	Actions []keyAction
}

// helperRequest is a validated helper request; only the field of Op is set.
type helperRequest struct {
	Op       string
	Capture  screenParams
	List     proto.WindowListParams
	Focus    proto.WindowFocusParams
	Keyboard keyboardRequest
	Mouse    proto.MouseClickParams
}

// encodeInputRequest writes the request line of an input operation.
func encodeInputRequest(op string, params any) []byte {
	line, err := json.Marshal(struct {
		Op     string `json:"op"`
		Params any    `json:"params"`
	}{op, params})
	if err != nil {
		panic(fmt.Sprintf("encode input request: %v", err))
	}
	return append(line, '\n')
}

// parseHelperRequest validates one request line. A line without "op" is a
// capture request in the form an Agent has always sent.
func parseHelperRequest(line []byte) (helperRequest, *proto.RPCError) {
	if len(line) > proto.InputRequestMaxBytes {
		return helperRequest{}, invalidScreenParam("helper request is %d bytes, above the %d byte limit", len(line), proto.InputRequestMaxBytes)
	}
	var probe map[string]json.RawMessage
	if json.NewDecoder(bytes.NewReader(line)).Decode(&probe) != nil || probe["op"] == nil {
		p, err := parseScreenRequest(line)
		if err != nil {
			return helperRequest{}, err
		}
		return helperRequest{Op: helperOpCapture, Capture: p}, nil
	}
	var env struct {
		Op     string          `json:"op"`
		Params json.RawMessage `json:"params"`
	}
	if err := decodeStrictErr(line, &env); err != nil {
		return helperRequest{}, invalidScreenParam("invalid helper request: %v", err)
	}
	req := helperRequest{Op: env.Op}
	var rpcErr *proto.RPCError
	switch env.Op {
	case helperOpWindowList:
		var p proto.WindowListParams
		if rpcErr = decodeOpParams(env.Params, &p); rpcErr == nil {
			req.List, rpcErr = normalizeWindowListParams(p)
		}
	case helperOpWindowFocus:
		var p proto.WindowFocusParams
		if rpcErr = decodeOpParams(env.Params, &p); rpcErr == nil {
			req.Focus, rpcErr = normalizeWindowFocusParams(p)
		}
	case helperOpKeyboardSend:
		var p proto.KeyboardSendParams
		if rpcErr = decodeOpParams(env.Params, &p); rpcErr == nil {
			req.Keyboard.Window = p.Window
			req.Keyboard.Actions, rpcErr = normalizeKeyboardParams(p)
		}
	case helperOpMouseClick:
		var p proto.MouseClickParams
		if rpcErr = decodeOpParams(env.Params, &p); rpcErr == nil {
			req.Mouse, rpcErr = normalizeMouseParams(p)
		}
	default:
		rpcErr = invalidScreenParam("unknown helper operation %q", env.Op)
	}
	if rpcErr != nil {
		return helperRequest{}, rpcErr
	}
	return req, nil
}

func decodeOpParams(raw json.RawMessage, v any) *proto.RPCError {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := decodeStrictErr(raw, v); err != nil {
		return invalidScreenParam("invalid helper request params: %v", err)
	}
	return nil
}

// inputErrorKinds are the helper error kinds that equal the proto code.
var inputErrorKinds = map[string]bool{
	proto.ErrWindowNotFound:  true,
	proto.ErrAmbiguousWindow: true,
	proto.ErrFocusFailed:     true,
	proto.ErrTargetMismatch:  true,
	proto.ErrTargetElevated:  true,
	proto.ErrInputFailed:     true,
	proto.ErrTimeout:         true,
}

// inputEnvelope wraps the outcome of an input operation for the pipe or
// stdout. An error that is not a *proto.RPCError becomes input_failed.
func inputEnvelope(result any, err error) screenHelperEnvelope {
	if err == nil {
		raw, mErr := json.Marshal(result)
		if mErr == nil {
			return screenHelperEnvelope{Input: raw}
		}
		err = mErr
	}
	e := screenHelperErrorFor(err)
	if e.Kind == screenKindCaptureFailed {
		e.Kind = proto.ErrInputFailed
	}
	return screenHelperEnvelope{Error: &e}
}

// decodeInputHelperOutput turns a helper's output into the operation's result
// JSON or a *proto.RPCError.
func decodeInputHelperOutput(out []byte) (json.RawMessage, error) {
	var env screenHelperEnvelope
	if err := json.Unmarshal(out, &env); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInputFailed, Message: "the input helper wrote output that is not valid JSON: " + err.Error()}
	}
	switch {
	case env.Input != nil && env.Error == nil && env.Result == nil:
		return env.Input, nil
	case env.Error != nil && env.Input == nil && env.Result == nil:
		return nil, mapInputHelperError(*env.Error)
	default:
		return nil, &proto.RPCError{Code: proto.ErrInputFailed, Message: "the input helper output has neither or both of input and error"}
	}
}

func mapInputHelperError(e screenHelperError) *proto.RPCError {
	switch {
	case inputErrorKinds[e.Kind]:
		return &proto.RPCError{Code: e.Kind, Message: e.Message}
	case e.Kind == screenKindInvalidRequest:
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: e.Message}
	case e.Kind == proto.ErrElevatedInputUnavailable || e.Kind == proto.ErrNoInteractiveSession:
		// Only the elevated service answers with these kinds.
		return &proto.RPCError{Code: e.Kind, Message: e.Message}
	case e.Kind == screenKindSecureDesktopActive:
		return &proto.RPCError{Code: proto.ErrSecureDesktopActive, Message: "the secure desktop (lock screen, logon screen, UAC prompt) is active: nothing was sent"}
	}
	return &proto.RPCError{Code: proto.ErrInputFailed, Message: fmt.Sprintf("the input helper reported unknown error kind %q: %s", e.Kind, e.Message)}
}
