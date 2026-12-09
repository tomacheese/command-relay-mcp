package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

func withCollector(t *testing.T, fn func(context.Context) ([]snapshotProcess, error)) {
	t.Helper()
	old := collectProcesses
	collectProcesses = fn
	t.Cleanup(func() { collectProcesses = old })
}

func TestProcessSnapshotHandlerSuccess(t *testing.T) {
	withCollector(t, func(context.Context) ([]snapshotProcess, error) {
		return []snapshotProcess{{PID: 2, Name: "b", Command: "b --x"}, {PID: 1, Name: "a", Command: "a"}}, nil
	})
	got, rpcErr := NewHostHandlers(nil).ProcessSnapshot(context.Background(), json.RawMessage(`{"filter":"B","limit":5}`))
	if rpcErr != nil {
		t.Fatalf("rpc error: %+v", rpcErr)
	}
	res := got.(proto.ProcessSnapshotResult)
	if res.MatchedCount != 1 || len(res.Processes) != 1 || res.Processes[0].PID != 2 || res.Processes[0].Command != "b --x" {
		t.Fatalf("result = %+v", res)
	}
}

func TestProcessSnapshotHandlerAcceptsEmptyParams(t *testing.T) {
	withCollector(t, func(context.Context) ([]snapshotProcess, error) { return []snapshotProcess{{PID: 1, Name: "a"}}, nil })
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{}`)} {
		got, rpcErr := NewHostHandlers(nil).ProcessSnapshot(context.Background(), raw)
		if rpcErr != nil || got.(proto.ProcessSnapshotResult).MatchedCount != 1 {
			t.Fatalf("params %q: got %+v, %+v", raw, got, rpcErr)
		}
	}
}

func TestProcessSnapshotHandlerErrors(t *testing.T) {
	unsupported := &proto.RPCError{Code: proto.ErrUnsupported, Message: "process_snapshot is not implemented on plan9"}
	tests := []struct {
		name     string
		raw      string
		collect  func(context.Context) ([]snapshotProcess, error)
		wantCode string
		wantMsg  string
	}{
		{"malformed params", `{"limit":"x"`, nil, proto.ErrInvalidRequest, "invalid process.snapshot params: unexpected end of JSON input"},
		{"bad sort", `{"sort":"bogus"}`, nil, proto.ErrInvalidRequest, `sort "bogus" is not one of pid, cpu, memory, elapsed`},
		{"collector failure", `{}`, func(context.Context) ([]snapshotProcess, error) { return nil, errors.New("boom") }, proto.ErrInternal, "list processes: boom"},
		{"unsupported passes through", `{}`, func(context.Context) ([]snapshotProcess, error) { return nil, unsupported }, proto.ErrUnsupported, unsupported.Message},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.collect != nil {
				withCollector(t, tt.collect)
			}
			_, rpcErr := NewHostHandlers(nil).ProcessSnapshot(context.Background(), json.RawMessage(tt.raw))
			if rpcErr == nil || rpcErr.Code != tt.wantCode || rpcErr.Message != tt.wantMsg {
				t.Fatalf("err = %+v, want %s %q", rpcErr, tt.wantCode, tt.wantMsg)
			}
		})
	}
}
