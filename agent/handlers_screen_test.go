package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

func withScreenCapture(t *testing.T, fn func(context.Context, screenParams) (proto.ScreenCaptureResult, error)) *int {
	t.Helper()
	calls := 0
	old := captureScreen
	captureScreen = func(ctx context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
		calls++
		return fn(ctx, p)
	}
	t.Cleanup(func() { captureScreen = old })
	return &calls
}

func TestScreenCaptureHandlerPassesNormalizedParams(t *testing.T) {
	var seen screenParams
	calls := withScreenCapture(t, func(_ context.Context, p screenParams) (proto.ScreenCaptureResult, error) {
		seen = p
		return proto.ScreenCaptureResult{Format: "png", Width: 7}, nil
	})
	got, rpcErr := NewHostHandlers(nil).ScreenCapture(context.Background(), json.RawMessage(`{"format":"png","monitor":"1"}`))
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	if res := got.(proto.ScreenCaptureResult); res.Format != "png" || res.Width != 7 {
		t.Fatalf("result = %+v", res)
	}
	if want := (screenParams{Monitor: "1", MaxWidth: 1920, Format: "png"}); seen != want || *calls != 1 {
		t.Fatalf("seam got %+v after %d calls, want %+v once", seen, *calls, want)
	}
}

func TestScreenCaptureHandlerAcceptsEmptyParams(t *testing.T) {
	withScreenCapture(t, func(context.Context, screenParams) (proto.ScreenCaptureResult, error) {
		return proto.ScreenCaptureResult{}, nil
	})
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`)} {
		if _, rpcErr := NewHostHandlers(nil).ScreenCapture(context.Background(), raw); rpcErr != nil {
			t.Fatalf("params %q: %+v", raw, rpcErr)
		}
	}
}

func TestScreenCaptureHandlerRejectsInvalidParamsBeforeCapture(t *testing.T) {
	calls := withScreenCapture(t, func(context.Context, screenParams) (proto.ScreenCaptureResult, error) {
		return proto.ScreenCaptureResult{}, nil
	})
	for _, raw := range []string{`{"max_width":10}`, `{"format":"bmp"}`, `[1]`} {
		_, rpcErr := NewHostHandlers(nil).ScreenCapture(context.Background(), json.RawMessage(raw))
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
			t.Fatalf("params %s: got %+v, want invalid_request", raw, rpcErr)
		}
	}
	if *calls != 0 {
		t.Fatalf("capture ran %d times for invalid params", *calls)
	}
}

func TestScreenCaptureHandlerMapsErrors(t *testing.T) {
	withScreenCapture(t, func(context.Context, screenParams) (proto.ScreenCaptureResult, error) {
		return proto.ScreenCaptureResult{}, errors.New("boom")
	})
	_, rpcErr := NewHostHandlers(nil).ScreenCapture(context.Background(), nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrCaptureFailed || rpcErr.Message != "boom" {
		t.Fatalf("got %+v, want capture_failed boom", rpcErr)
	}

	withScreenCapture(t, func(context.Context, screenParams) (proto.ScreenCaptureResult, error) {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "no console"}
	})
	_, rpcErr = NewHostHandlers(nil).ScreenCapture(context.Background(), nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrNoInteractiveSession || rpcErr.Message != "no console" {
		t.Fatalf("got %+v, want no_interactive_session passed through", rpcErr)
	}
}
