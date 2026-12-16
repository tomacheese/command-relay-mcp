package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"command-relay-mcp/agent"
)

func requiredInputs(t *testing.T, tool *mcp.Tool) []string {
	t.Helper()
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("marshal %q input schema: %v", tool.Name, err)
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(schemaJSON, &schema); err != nil {
		t.Fatalf("unmarshal %q input schema: %v", tool.Name, err)
	}
	return schema.Required
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestMCPServer_KillOnTimeoutIsRequiredByExecutionStartingToolsOnly(t *testing.T) {
	session, _ := connectTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools.Tools {
		byName[tool.Name] = tool
	}

	for _, name := range []string{"command_exec", "process_start"} {
		if !contains(requiredInputs(t, byName[name]), "kill_on_timeout") {
			t.Errorf("%s does not list kill_on_timeout as required", name)
		}
		if !strings.Contains(byName[name].Description, "kill_on_timeout is required") {
			t.Errorf("%s description does not state that kill_on_timeout is required", name)
		}
	}
	if _, ok := inputSchemaProperties(t, byName["command_read"])["kill_on_timeout"]; ok {
		t.Error("command_read advertises kill_on_timeout")
	}
}

func TestMCPServer_CommandExecWithoutKillOnTimeoutIsRejectedAndNotForwarded(t *testing.T) {
	session, d := connectTestSession(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "command_exec",
		Arguments: map[string]any{"device_id": "pine", "command": "true"},
	})
	rejected := err != nil || (res != nil && res.IsError)
	if !rejected {
		t.Fatalf("a call without kill_on_timeout succeeded: %+v", res)
	}
	if err == nil {
		var text string
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				text += tc.Text
			}
		}
		if !strings.Contains(text, "kill_on_timeout") {
			t.Fatalf("error text %q does not name kill_on_timeout", text)
		}
	}
	if d.lastCommandParams != nil {
		t.Fatalf("the rejected call reached the Agent: %s", d.lastCommandParams)
	}
}

func TestMCPServer_CommandExecForwardsKillOnTimeout(t *testing.T) {
	for _, want := range []bool{true, false} {
		session, d := connectTestSession(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "command_exec",
			Arguments: map[string]any{"device_id": "pine", "command": "true", "kill_on_timeout": want},
		})
		cancel()
		if err != nil || res.IsError {
			t.Fatalf("CallTool err=%v res=%+v", err, res)
		}
		var forwarded agent.CommandExecParams
		if err := json.Unmarshal(d.lastCommandParams, &forwarded); err != nil {
			t.Fatal(err)
		}
		if forwarded.KillOnTimeout == nil || *forwarded.KillOnTimeout != want {
			t.Fatalf("forwarded kill_on_timeout = %v, want %v", forwarded.KillOnTimeout, want)
		}
	}
}

func TestMCPServer_CommandReadSendsNullKillOnTimeout(t *testing.T) {
	out := CommandReadToolParams{DeviceID: "pine", Command: "true"}.toAgentParams(&mcp.CallToolRequest{})
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"kill_on_timeout":null`) {
		t.Fatalf("command.read params %s do not carry a null kill_on_timeout", raw)
	}
}

func TestProcessStartParamsForwardKillOnTimeout(t *testing.T) {
	f := false
	out := processStartParams(&mcp.CallToolRequest{}, ProcessStartToolParams{Command: "true", KillOnTimeout: &f})
	if out.KillOnTimeout == nil || *out.KillOnTimeout {
		t.Fatalf("KillOnTimeout = %v, want a pointer to false", out.KillOnTimeout)
	}
}

func TestBatchCall_EntryWithoutKillOnTimeoutFailsAloneWithInvalidRequest(t *testing.T) {
	e := newBatchEnv(t)
	e.addDevice("a", echoReply)

	out, res := e.batch(map[string]any{"calls": []any{
		map[string]any{"id": "missing", "tool": "command_exec", "arguments": map[string]any{"device_id": "a", "command": "true"}},
		map[string]any{"id": "given", "tool": "command_exec", "arguments": map[string]any{"device_id": "a", "command": "true", "kill_on_timeout": false}},
	}})
	if res.IsError {
		t.Fatalf("batch_call returned tool error: %v", errorText(t, res))
	}
	if len(out.Results) != 2 {
		t.Fatalf("results = %+v", out.Results)
	}
	missing, given := out.Results[0], out.Results[1]
	if missing.Status != "error" || missing.Error == nil || missing.Error.Code != "invalid_request" {
		t.Fatalf("missing = %+v (error %+v)", missing, missing.Error)
	}
	if given.Status != "ok" {
		t.Fatalf("given = %+v", given)
	}
}
