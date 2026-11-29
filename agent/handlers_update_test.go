package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/selfupdate"
)

var _ UpdateController = (*selfupdate.Controller)(nil)

// stubUpdateController is a hand-driven UpdateController.
type stubUpdateController struct {
	mu         sync.Mutex
	status     proto.UpdateStatus
	changes    chan struct{}
	triggerRes bool
	triggerErr error
}

func newStubUpdateController(status proto.UpdateStatus) *stubUpdateController {
	return &stubUpdateController{status: status, changes: make(chan struct{}, 1)}
}

func (s *stubUpdateController) Status() proto.UpdateStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

func (s *stubUpdateController) Changes() <-chan struct{} { return s.changes }

func (s *stubUpdateController) Trigger() (bool, error) { return s.triggerRes, s.triggerErr }

func (s *stubUpdateController) set(status proto.UpdateStatus) {
	s.mu.Lock()
	s.status = status
	s.mu.Unlock()
	select {
	case s.changes <- struct{}{}:
	default:
	}
}

func TestUpdateHandlers_Check(t *testing.T) {
	tests := []struct {
		name       string
		started    bool
		err        error
		wantResult string
		wantErr    *proto.RPCError
	}{
		{name: "started", started: true, wantResult: `{"started":true}`},
		{name: "already running", started: false, wantResult: `{"started":false}`},
		{
			name:    "disabled",
			err:     fmt.Errorf("%w: development build", selfupdate.ErrDisabled),
			wantErr: &proto.RPCError{Code: proto.ErrUnsupported, Message: "auto-update is disabled: development build"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctl := newStubUpdateController(proto.UpdateStatus{State: proto.UpdateStateUnknown})
			ctl.triggerRes, ctl.triggerErr = tt.started, tt.err

			d := NewDispatcher()
			d.Handle(proto.MethodUpdateCheck, NewUpdateHandlers(ctl).Check)
			resp := d.Dispatch(context.Background(), &proto.Request{Type: proto.TypeRequest, RequestID: "1", Method: proto.MethodUpdateCheck, Params: json.RawMessage(`{}`)})

			if tt.wantErr != nil {
				if resp.Error == nil || *resp.Error != *tt.wantErr {
					t.Fatalf("error = %+v, want %+v", resp.Error, tt.wantErr)
				}
				return
			}
			if resp.Error != nil {
				t.Fatalf("unexpected error: %+v", resp.Error)
			}
			if string(resp.Result) != tt.wantResult {
				t.Fatalf("result = %s, want %s", resp.Result, tt.wantResult)
			}
		})
	}
}
