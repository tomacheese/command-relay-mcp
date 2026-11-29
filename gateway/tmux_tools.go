package gateway

import (
	"context"
	"encoding/json"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type tmuxSendInput struct {
	DeviceID string               `json:"device_id"`
	PaneID   string               `json:"pane_id"`
	Steps    []agent.TmuxSendStep `json:"steps"`
}

type tmuxNewSessionInput struct {
	DeviceID string `json:"device_id"`
	Session  string `json:"session"`
	Cwd      string `json:"cwd,omitempty"`
}

type tmuxKillSessionInput struct {
	DeviceID string `json:"device_id"`
	Session  string `json:"session"`
}

func registerTmuxTools(server *mcp.Server, reg *Registry) {
	// No annotations on tmux_send, like command_exec: typing into a pane has
	// the same authority, so clients must keep treating it as destructive.
	addTmuxTool[tmuxSendInput, agent.TmuxSendResult](server, reg, &mcp.Tool{
		Name: "tmux_send",
		Description: "Type into one existing tmux pane, identified by its pane ID from tmux_panes (for example %3). " +
			"steps run in order, and each step has exactly one of text (typed literally, newlines included, no shell quoting needed) " +
			"or key (a named key such as Enter, Escape, Tab, BSpace, Up, F1, C-c, M-x). " +
			"At most 64 steps and 16384 bytes per text step. A missing or dead pane fails before anything is sent. " +
			"This has the same authority as command_exec.",
	}, proto.MethodTmuxSend, func(in tmuxSendInput) (string, any) {
		return in.DeviceID, agent.TmuxSendParams{PaneID: in.PaneID, Steps: in.Steps}
	})

	notDestructive := false
	addTmuxTool[tmuxNewSessionInput, agent.TmuxNewSessionResult](server, reg, &mcp.Tool{
		Name: "tmux_new_session",
		Description: "Create a detached tmux session running the default shell, optionally in an existing directory cwd. " +
			"The name may contain letters, digits, underscores, and hyphens. Returns the session ID and the pane ID to pass to tmux_send. " +
			"The session ends when the Agent service stops or restarts.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &notDestructive},
	}, proto.MethodTmuxNewSession, func(in tmuxNewSessionInput) (string, any) {
		return in.DeviceID, agent.TmuxNewSessionParams{Session: in.Session, Cwd: in.Cwd}
	})

	destructive := true
	addTmuxTool[tmuxKillSessionInput, agent.TmuxKillSessionResult](server, reg, &mcp.Tool{
		Name:        "tmux_kill_session",
		Description: "Kill one tmux session, selected by its exact name or by its session ID such as $1, together with everything running in it.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, proto.MethodTmuxKillSession, func(in tmuxKillSessionInput) (string, any) {
		return in.DeviceID, agent.TmuxKillSessionParams{Session: in.Session}
	})
}

// addTmuxTool registers a tool that forwards its typed input to one Agent
// method and decodes the Agent result into Out.
func addTmuxTool[In, Out any](server *mcp.Server, reg *Registry, tool *mcp.Tool, method string, toParams func(In) (deviceID string, params any)) {
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		var out Out
		deviceID, params := toParams(in)
		raw, err := deviceCall(ctx, reg, deviceID, method, params)
		if err != nil {
			return nil, out, err
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, out, err
		}
		return nil, out, nil
	})
}
