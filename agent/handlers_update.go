package agent

import (
	"context"
	"encoding/json"

	"command-relay-mcp/internal/proto"
)

// UpdateSource exposes the Agent's auto-update state to the Gateway
// connection.
type UpdateSource interface {
	Status() proto.UpdateStatus
	// Changes is signaled after every state change. A signal may be stale;
	// receivers re-read Status.
	Changes() <-chan struct{}
}

// UpdateController is an UpdateSource that can also run an update check on
// request. *selfupdate.Controller implements it.
type UpdateController interface {
	UpdateSource
	Trigger() (started bool, err error)
}

type UpdateHandlers struct {
	ctl UpdateController
}

func NewUpdateHandlers(ctl UpdateController) *UpdateHandlers {
	return &UpdateHandlers{ctl: ctl}
}

// Check implements update.check: it queues one update check and returns
// without waiting for its outcome, which is reported through the update
// status. Disabled auto-update is reported as unsupported.
func (h *UpdateHandlers) Check(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	started, err := h.ctl.Trigger()
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: err.Error()}
	}
	return proto.UpdateCheckResult{Started: started}, nil
}
