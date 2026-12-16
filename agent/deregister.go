package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"time"

	"command-relay-mcp/internal/proto"
	"github.com/coder/websocket"
)

// DeregisterTimeout bounds one Deregister call; uninstall must not hang on an
// unreachable Gateway.
const DeregisterTimeout = 10 * time.Second

// Deregister opens a short-lived authenticated session to the Gateway and asks
// it to forget cfg.DeviceID. It returns nil only after the Gateway has
// acknowledged the removal. The Gateway registers the device for the instant
// before it removes it, so the caller must stop the installed Agent first or
// that Agent would reconnect and register itself again.
func Deregister(ctx context.Context, cfg Config) error {
	ws, _, err := websocket.Dial(ctx, cfg.GatewayURL, nil)
	if err != nil {
		return cfg.redactGatewayErr(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(proto.MaxRPCMessageBytes)

	hello, err := json.Marshal(proto.Hello{
		Type: proto.TypeHello, DeviceID: cfg.DeviceID, DeviceSecret: cfg.DeviceSecret,
		AgentVersion: cfg.AgentVersion, OS: runtime.GOOS, Arch: runtime.GOARCH,
	})
	if err != nil {
		return err
	}
	frame, err := json.Marshal(proto.DeregisterMessage{Type: proto.TypeDeregister, DeviceID: cfg.DeviceID})
	if err != nil {
		return err
	}
	for _, data := range [][]byte{hello, frame} {
		if err := ws.Write(ctx, websocket.MessageText, data); err != nil {
			return fmt.Errorf("send to the Gateway: %w", err)
		}
	}

	_, data, err := ws.Read(ctx)
	if err != nil {
		return fmt.Errorf("wait for the Gateway's acknowledgement: %w", err)
	}
	var reply struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &reply); err != nil || reply.Type != proto.TypeDeregisterAck {
		return fmt.Errorf("unexpected reply from the Gateway (type %q)", reply.Type)
	}
	return nil
}
