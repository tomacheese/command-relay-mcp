package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"command-relay-mcp/internal/proto"
)

// runInput is a seam so tests can replace the OS-specific execution. params
// is the proto params struct of op, already validated; the helper normalizes
// it again.
var runInput = platformRunInput

// WindowList implements window.list: a read-only list of visible top-level
// windows.
func (h *HostHandlers) WindowList(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.WindowListParams
	if rpcErr := decodeInputParams(proto.MethodWindowList, raw, &p); rpcErr != nil {
		return nil, rpcErr
	}
	p, rpcErr := normalizeWindowListParams(p)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return callInput(ctx, helperOpWindowList, p)
}

// WindowFocus implements window.focus.
func (h *HostHandlers) WindowFocus(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.WindowFocusParams
	if rpcErr := decodeInputParams(proto.MethodWindowFocus, raw, &p); rpcErr != nil {
		return nil, rpcErr
	}
	p, rpcErr := normalizeWindowFocusParams(p)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return callInput(ctx, helperOpWindowFocus, p)
}

// KeyboardSend implements keyboard.send.
func (h *HostHandlers) KeyboardSend(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.KeyboardSendParams
	if rpcErr := decodeInputParams(proto.MethodKeyboardSend, raw, &p); rpcErr != nil {
		return nil, rpcErr
	}
	if _, rpcErr := normalizeKeyboardParams(p); rpcErr != nil {
		return nil, rpcErr
	}
	return callInput(ctx, helperOpKeyboardSend, p)
}

// MouseClick implements mouse.click.
func (h *HostHandlers) MouseClick(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p proto.MouseClickParams
	if rpcErr := decodeInputParams(proto.MethodMouseClick, raw, &p); rpcErr != nil {
		return nil, rpcErr
	}
	p, rpcErr := normalizeMouseParams(p)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return callInput(ctx, helperOpMouseClick, p)
}

// decodeInputParams reads params strictly: these methods can send input, so an
// unknown field is an error rather than ignored. The error never echoes the
// params, which can hold typed text.
func decodeInputParams(method string, raw json.RawMessage, v any) *proto.RPCError {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	if err := decodeStrictErr(raw, v); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return invalidScreenParam("invalid %s params: field %q has the wrong type", method, typeErr.Field)
		}
		return invalidScreenParam("invalid %s params: %v", method, err)
	}
	return nil
}

func callInput(ctx context.Context, op string, params any) (any, *proto.RPCError) {
	res, err := runInput(ctx, op, params)
	if err != nil {
		var rpc *proto.RPCError
		if errors.As(err, &rpc) {
			return nil, rpc
		}
		return nil, &proto.RPCError{Code: proto.ErrInputFailed, Message: err.Error()}
	}
	return res, nil
}

func unsupportedInput(goos string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrUnsupported, Message: fmt.Sprintf("window and input tools are not available on %s", goos)}
}
