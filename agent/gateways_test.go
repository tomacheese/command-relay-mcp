package agent

import (
	"bytes"
	"log"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestGateways(t *testing.T) {
	base := Config{DeviceID: "pc1", DeviceSecret: "primary-secret", GatewayURL: "ws://a/agent/ws"}
	with := func(url, secret string) Config {
		c := base
		c.GatewayURL2, c.DeviceSecret2 = url, secret
		return c
	}
	second := with("ws://b/agent/ws", "second-secret")
	second.GatewayURL, second.DeviceSecret = "ws://b/agent/ws", "second-secret"

	for _, tc := range []struct {
		name    string
		in      Config
		want    []Config
		wantLog bool
	}{
		{"unset", base, []Config{base}, false},
		{"secret only", with("", "second-secret"), []Config{with("", "second-secret")}, false},
		{"valid", with("ws://b/agent/ws", "second-secret"), []Config{with("ws://b/agent/ws", "second-secret"), second}, false},
		{"missing secret", with("ws://b/agent/ws", ""), []Config{with("ws://b/agent/ws", "")}, true},
		{"duplicate URL", with("ws://a/agent/ws", "second-secret"), []Config{with("ws://a/agent/ws", "second-secret")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			if got := tc.in.Gateways(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Gateways() = %+v, want %+v", got, tc.want)
			}
			if (logs.Len() > 0) != tc.wantLog {
				t.Errorf("log = %q, want a line: %v", logs.String(), tc.wantLog)
			}
			if strings.Contains(logs.String(), "secret-") || strings.Contains(logs.String(), "primary-secret") || strings.Contains(logs.String(), "second-secret") {
				t.Errorf("log leaks a secret: %q", logs.String())
			}
		})
	}
}
