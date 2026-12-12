package agent

import (
	"context"
	"strings"
	"testing"
)

func TestRedactedGatewayURL(t *testing.T) {
	tests := map[string]string{
		"wss://user:hunter2@gw.example/agent/ws": "wss://user:xxxxx@gw.example/agent/ws",
		"wss://gw.example/agent/ws":              "wss://gw.example/agent/ws",
		"wss://user@gw.example/agent/ws":         "wss://user@gw.example/agent/ws",
		"ws://user:hunter2@bad host/":            redactedInvalidURL,
		"user:hunter2@host/x":                    redactedInvalidURL,
		"ws://user:p%40ss%3Aw0rd@gw.example/":    "ws://user:xxxxx@gw.example/",
	}
	for in, want := range tests {
		if got := (Config{GatewayURL: in}).RedactedGatewayURL(); got != want {
			t.Errorf("RedactedGatewayURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunOnceDialErrorOmitsPassword(t *testing.T) {
	for _, raw := range []string{
		"ws://user:hunter2@bad host/",
		"ws://user:hunter2@host/\n",
		"ws://user:hunter2@host/\t",
		"ws://user:hunter2@127.0.0.1:1/agent/ws",
		"user:hunter2@host/x",
	} {
		c := &Connection{cfg: Config{GatewayURL: raw}}
		err := c.runOnce(context.Background())
		if err == nil {
			t.Fatalf("runOnce(%q) succeeded, want a dial error", raw)
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("runOnce(%q) error leaks the password: %v", raw, err)
		}
	}
}
