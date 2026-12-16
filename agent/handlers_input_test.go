package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

type inputCallRecord struct {
	op     string
	params any
}

func withRunInput(t *testing.T, result json.RawMessage, err error) *[]inputCallRecord {
	t.Helper()
	var calls []inputCallRecord
	old := runInput
	runInput = func(_ context.Context, op string, params any) (json.RawMessage, error) {
		calls = append(calls, inputCallRecord{op, params})
		return result, err
	}
	t.Cleanup(func() { runInput = old })
	return &calls
}

func TestInputHandlersPassNormalizedParams(t *testing.T) {
	text := "hi"
	cases := []struct {
		name   string
		call   func(*HostHandlers, json.RawMessage) (any, *proto.RPCError)
		raw    string
		op     string
		params any
	}{
		{"window list", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.WindowList(context.Background(), r)
		},
			`{"process":"notepad"}`, helperOpWindowList, proto.WindowListParams{Process: "notepad", Limit: 100}},
		{"window list empty", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.WindowList(context.Background(), r)
		},
			``, helperOpWindowList, proto.WindowListParams{Limit: 100}},
		{"window focus", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.WindowFocus(context.Background(), r)
		},
			`{"window":42}`, helperOpWindowFocus, proto.WindowFocusParams{Window: 42}},
		{"keyboard", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.KeyboardSend(context.Background(), r)
		},
			`{"window":42,"steps":[{"text":"hi"}]}`, helperOpKeyboardSend, proto.KeyboardSendParams{Window: 42, Steps: []proto.KeyboardStep{{Text: &text}}}},
		{"mouse", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.MouseClick(context.Background(), r)
		},
			`{"window":42,"x":3,"y":4}`, helperOpMouseClick, proto.MouseClickParams{Window: 42, X: 3, Y: 4, Button: "left", Clicks: 1}},
		{"focus elevated", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.WindowFocus(context.Background(), r)
		},
			`{"window":42,"elevated":true}`, helperOpWindowFocus, proto.WindowFocusParams{Window: 42, Elevated: true}},
		{"keyboard elevated", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.KeyboardSend(context.Background(), r)
		},
			`{"window":42,"steps":[{"text":"hi"}],"elevated":true}`, helperOpKeyboardSend, proto.KeyboardSendParams{Window: 42, Steps: []proto.KeyboardStep{{Text: &text}}, Elevated: true}},
		{"mouse elevated", func(h *HostHandlers, r json.RawMessage) (any, *proto.RPCError) {
			return h.MouseClick(context.Background(), r)
		},
			`{"window":42,"x":3,"y":4,"elevated":true}`, helperOpMouseClick, proto.MouseClickParams{Window: 42, X: 3, Y: 4, Button: "left", Clicks: 1, Elevated: true}},
	}
	for _, c := range cases {
		calls := withRunInput(t, json.RawMessage(`{"ok":true}`), nil)
		got, rpcErr := c.call(NewHostHandlers(nil), json.RawMessage(c.raw))
		if rpcErr != nil {
			t.Errorf("%s: %+v", c.name, rpcErr)
			continue
		}
		if string(got.(json.RawMessage)) != `{"ok":true}` {
			t.Errorf("%s: result = %s", c.name, got)
		}
		if len(*calls) != 1 || (*calls)[0].op != c.op || !reflect.DeepEqual((*calls)[0].params, c.params) {
			t.Errorf("%s: seam saw %+v, want one call %s %+v", c.name, *calls, c.op, c.params)
		}
	}
}

func TestInputHandlersRejectInvalidParamsBeforeRunning(t *testing.T) {
	calls := withRunInput(t, nil, nil)
	h := NewHostHandlers(nil)
	ctx := context.Background()
	cases := []struct {
		name string
		call func() (any, *proto.RPCError)
		msg  string
	}{
		{"unknown field", func() (any, *proto.RPCError) { return h.WindowList(ctx, json.RawMessage(`{"cmd":"x"}`)) }, `invalid window.list params: json: unknown field "cmd"`},
		{"window list has no elevated option", func() (any, *proto.RPCError) { return h.WindowList(ctx, json.RawMessage(`{"elevated":true}`)) }, `invalid window.list params: json: unknown field "elevated"`},
		{"wrong type", func() (any, *proto.RPCError) { return h.MouseClick(ctx, json.RawMessage(`{"window":"abc"}`)) }, `invalid mouse.click params: field "window" has the wrong type`},
		{"no steps", func() (any, *proto.RPCError) { return h.KeyboardSend(ctx, json.RawMessage(`{"window":1}`)) }, "steps must have 1 to 64 entries, got 0"},
		{"bad chord", func() (any, *proto.RPCError) {
			return h.KeyboardSend(ctx, json.RawMessage(`{"window":1,"steps":[{"key":"Nope"}]}`))
		}, `step 0: unknown key "Nope" in key chord "Nope"`},
		{"focus without target", func() (any, *proto.RPCError) { return h.WindowFocus(ctx, nil) }, "window or at least one of process and title is required"},
	}
	for _, c := range cases {
		_, rpcErr := c.call()
		wantInvalid(t, c.name, rpcErr, c.msg)
	}
	if len(*calls) != 0 {
		t.Fatalf("runInput ran %d times for invalid params", len(*calls))
	}
}

func TestInputHandlerMapsErrors(t *testing.T) {
	withRunInput(t, nil, errors.New("boom"))
	_, rpcErr := NewHostHandlers(nil).WindowList(context.Background(), nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrInputFailed || rpcErr.Message != "boom" {
		t.Fatalf("got %+v, want input_failed boom", rpcErr)
	}
	withRunInput(t, nil, &proto.RPCError{Code: proto.ErrTargetMismatch, Message: "after 1 step"})
	_, rpcErr = NewHostHandlers(nil).WindowList(context.Background(), nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrTargetMismatch || rpcErr.Message != "after 1 step" {
		t.Fatalf("got %+v, want target_mismatch passed through", rpcErr)
	}
}
