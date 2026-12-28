package main

import (
	"strings"
	"testing"

	"command-relay-mcp/deploy/systemd"
)

var requiredEnv = []string{"DEVICE_ID=pc1", "DEVICE_SECRET=s3cret", "GATEWAY_URL=wss://gw.example/agent/ws"}

func TestRenderUnit_CopiesSettingsInKeyOrder(t *testing.T) {
	environ := append([]string{"AUTO_UPDATE_ENABLED=false", "UNRELATED=1", "HISTORY_DB_PATH=/data/h.db"}, requiredEnv...)
	got, err := renderUnit(systemd.Unit, environ)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		`Environment="DEVICE_ID=pc1"`,
		`Environment="DEVICE_SECRET=s3cret"`,
		`Environment="GATEWAY_URL=wss://gw.example/agent/ws"`,
		`Environment="AUTO_UPDATE_ENABLED=false"`,
		`Environment="HISTORY_DB_PATH=/data/h.db"`,
	}
	last := -1
	for _, line := range want {
		i := strings.Index(got, line)
		if i <= last {
			t.Fatalf("%q missing or out of order in:\n%s", line, got)
		}
		last = i
	}
	if strings.Contains(got, "UNRELATED") || strings.Contains(got, defaultHistoryDBEnvLine) {
		t.Fatalf("unexpected content:\n%s", got)
	}
}

func TestRenderUnit_DefaultHistoryDB(t *testing.T) {
	got, err := renderUnit(systemd.Unit, requiredEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "\n"+defaultHistoryDBEnvLine+"\n") {
		t.Fatalf("default HISTORY_DB_PATH line missing:\n%s", got)
	}
}

func TestRenderUnit_MissingRequired(t *testing.T) {
	_, err := renderUnit(systemd.Unit, []string{"DEVICE_ID=pc1", "DEVICE_SECRET=x"})
	if err == nil || err.Error() != "required env var GATEWAY_URL not set" {
		t.Fatalf("error = %v", err)
	}
}

func TestRenderUnit_EscapesAndRejects(t *testing.T) {
	got, err := renderUnit(systemd.Unit, []string{"DEVICE_ID=a", "DEVICE_SECRET=p\"w\\d%h $x", "GATEWAY_URL=u"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `Environment="DEVICE_SECRET=p\"w\\d%%h $x"`; !strings.Contains(got, want) {
		t.Fatalf("want %s in:\n%s", want, got)
	}
	_, err = renderUnit(systemd.Unit, []string{"DEVICE_ID=a", "DEVICE_SECRET=x\nExecStart=/bin/evil", "GATEWAY_URL=u"})
	if err == nil || !strings.Contains(err.Error(), "DEVICE_SECRET") || strings.Contains(err.Error(), "evil") {
		t.Fatalf("error = %v", err)
	}
}

// Guards the template against drifting from the renderer: everything except
// the Environment= block must pass through unchanged and in order.
func TestRenderUnit_KeepsTemplateDirectives(t *testing.T) {
	got, err := renderUnit(systemd.Unit, requiredEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(systemd.Unit, defaultHistoryDBEnvLine+"\n") {
		t.Fatalf("template lacks %q", defaultHistoryDBEnvLine)
	}
	rest := got
	for _, line := range strings.Split(systemd.Unit, "\n") {
		if strings.HasPrefix(line, "Environment=") {
			continue
		}
		i := strings.Index(rest, line+"\n")
		if line != "" && i < 0 {
			t.Fatalf("template line %q lost or reordered", line)
		}
		if line != "" {
			rest = rest[i+len(line)+1:]
		}
	}
	for _, directive := range []string{"ExecStart=%h/.local/bin/command-relay-agent", "KillMode=control-group", "Restart=on-failure", "RestartSec=5", "TimeoutStopSec=30", "StateDirectory=command-relay-agent"} {
		if !strings.Contains(got, "\n"+directive+"\n") {
			t.Errorf("rendered unit lacks %q", directive)
		}
	}
}

func TestRenderUnit_TemplateWithoutEnvironment(t *testing.T) {
	if _, err := renderUnit("[Service]\nExecStart=/x\n", requiredEnv); err == nil {
		t.Fatal("want an error")
	}
}

func TestUnitAndBinDirs(t *testing.T) {
	cases := []struct{ home, xdg, want string }{
		{"/home/a", "", "/home/a/.config/systemd/user"},
		{"/home/a", "/cfg", "/cfg/systemd/user"},
		{"/home/a", "relative", "/home/a/.config/systemd/user"},
	}
	for _, c := range cases {
		if got := unitDir(c.home, c.xdg); got != c.want {
			t.Errorf("unitDir(%q, %q) = %q, want %q", c.home, c.xdg, got, c.want)
		}
	}
	if got := binDir("/home/a"); got != "/home/a/.local/bin" {
		t.Errorf("binDir = %q", got)
	}
	if got := dropInDir("/u"); got != "/u/command-relay-agent.service.d" {
		t.Errorf("dropInDir = %q", got)
	}
}

func TestRejectArgs(t *testing.T) {
	if err := rejectArgs("install", nil); err != nil {
		t.Fatal(err)
	}
	if err := rejectArgs("install", []string{"--purge-data"}); err == nil || err.Error() != `unexpected argument "--purge-data" for install` {
		t.Fatalf("error = %v", err)
	}
}

func TestRenderUnit_SecondGateway(t *testing.T) {
	got, err := renderUnit(systemd.Unit, append([]string{"GATEWAY_URL_2=wss://b/agent/ws", "DEVICE_SECRET_2=0ther"}, requiredEnv...))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`Environment="GATEWAY_URL_2=wss://b/agent/ws"`, `Environment="DEVICE_SECRET_2=0ther"`} {
		if !strings.Contains(got, want) {
			t.Errorf("unit lacks %s", want)
		}
	}
	env := parseUnitEnv(got)
	if env["GATEWAY_URL_2"] != "wss://b/agent/ws" || env["DEVICE_SECRET_2"] != "0ther" {
		t.Errorf("read back GATEWAY_URL_2 = %q, DEVICE_SECRET_2 = %q", env["GATEWAY_URL_2"], env["DEVICE_SECRET_2"])
	}
}
