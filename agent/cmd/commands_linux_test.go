//go:build linux

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/version"
)

// fakeManager replaces the systemd user manager and returns the recorded
// systemctl calls; failOn makes the call whose joined args equal it fail.
func fakeManager(t *testing.T, failOn string) *[]string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("DEVICE_ID", "pc1")
	t.Setenv("DEVICE_SECRET", "s3cret")
	t.Setenv("GATEWAY_URL", "wss://gw.example/agent/ws")
	var calls []string
	origRun, origLook, origLinger := runSystemctl, lookPath, lingerDisabled
	t.Cleanup(func() { runSystemctl, lookPath, lingerDisabled = origRun, origLook, origLinger })
	origDeregister := deregisterFromGateway
	t.Cleanup(func() { deregisterFromGateway = origDeregister })
	deregisterFromGateway = func(context.Context, agent.Config) error { return nil }
	lookPath = func(string) (string, error) { return "/usr/bin/systemctl", nil }
	lingerDisabled = func() bool { return false }
	runSystemctl = func(args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		if joined == failOn {
			return "boom", errors.New("exit status 1")
		}
		return "active", nil
	}
	return &calls
}

func paths(t *testing.T) installedPaths {
	t.Helper()
	p, err := resolvePaths()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstall_WritesUnitAndBinaryThenEnables(t *testing.T) {
	calls := fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	p := paths(t)
	info, err := os.Stat(p.unitPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unit stat = %v, %v", info, err)
	}
	unit, _ := os.ReadFile(p.unitPath)
	if !strings.Contains(string(unit), `Environment="DEVICE_SECRET=s3cret"`) {
		t.Fatalf("unit lacks the secret:\n%s", unit)
	}
	if info, err := os.Stat(p.binPath); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("binary stat = %v, %v", info, err)
	}
	if want := []string{"daemon-reload", "enable --now command-relay-agent.service"}; !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
}

func TestInstall_RefusesExistingUnitAndDropIn(t *testing.T) {
	fakeManager(t, "")
	p := paths(t)
	if err := os.MkdirAll(p.unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.unitPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runInstall(nil); err == nil || !strings.Contains(err.Error(), "already installed; run uninstall first") {
		t.Fatalf("error = %v", err)
	}
	os.Remove(p.unitPath)
	if err := os.Mkdir(dropInDir(p.unitDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runInstall(nil); err == nil || !strings.Contains(err.Error(), dropInDir(p.unitDir)) {
		t.Fatalf("error = %v", err)
	}
	if exists(p.binPath) {
		t.Fatal("binary was installed despite the refusal")
	}
}

func TestInstall_RollsBackUnitWhenEnableFails(t *testing.T) {
	calls := fakeManager(t, "enable --now command-relay-agent.service")
	err := runInstall(nil)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v", err)
	}
	if exists(paths(t).unitPath) {
		t.Fatal("unit file was left behind")
	}
	if want := []string{"daemon-reload", "enable --now command-relay-agent.service", "daemon-reload"}; !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
}

func TestInstall_RejectsBadInputBeforeWriting(t *testing.T) {
	fakeManager(t, "")
	t.Setenv("DEVICE_SECRET", "")
	if err := runInstall(nil); err == nil || !strings.Contains(err.Error(), "DEVICE_SECRET") {
		t.Fatalf("error = %v", err)
	}
	if err := runInstall([]string{"x"}); err == nil {
		t.Fatal("want an argument error")
	}
	if exists(paths(t).unitDir) {
		t.Fatal("something was written")
	}
}

func TestUninstall_KeepsBinaryAndFailsWhenMissing(t *testing.T) {
	calls := fakeManager(t, "")
	if err := runUninstall(nil); !errors.Is(err, errUnitNotInstalled) {
		t.Fatalf("error = %v", err)
	}
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	p := paths(t)
	if err := os.Mkdir(dropInDir(p.unitDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runUninstall(nil); err != nil {
		t.Fatal(err)
	}
	if exists(p.unitPath) || !exists(p.binPath) || !exists(dropInDir(p.unitDir)) {
		t.Fatal("uninstall must remove only the unit file")
	}
	if want := []string{"disable --now command-relay-agent.service", "daemon-reload"}; !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
}

func TestUninstall_KeepsUnitWhenDisableFails(t *testing.T) {
	fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	runSystemctl = func(args ...string) (string, error) { return "nope", errors.New("exit status 1") }
	if err := runUninstall(nil); err == nil {
		t.Fatal("want an error")
	}
	if !exists(paths(t).unitPath) {
		t.Fatal("unit file must stay so the uninstall can be retried")
	}
}

func TestStartStopStatus(t *testing.T) {
	calls := fakeManager(t, "")
	for _, run := range []func([]string) error{runStart, runStop, runStatus} {
		if err := run(nil); !errors.Is(err, errUnitNotInstalled) {
			t.Fatalf("error = %v", err)
		}
	}
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	runSystemctl = func(args ...string) (string, error) {
		*calls = append(*calls, strings.Join(args, " "))
		return "inactive", errors.New("exit status 3")
	}
	if err := runStatus(nil); err != nil {
		t.Fatalf("a stopped unit is not an error: %v", err)
	}
	runSystemctl = func(args ...string) (string, error) {
		*calls = append(*calls, strings.Join(args, " "))
		return "", nil
	}
	if err := runStart(nil); err != nil {
		t.Fatal(err)
	}
	if err := runStop(nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"is-active command-relay-agent.service", "start command-relay-agent.service", "stop command-relay-agent.service"}
	if !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
}

func TestInstallBinary_SkipsWhenAlreadyDestination(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "agent")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	if err := installBinary(link); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("destination was replaced: %v %v", info, err)
	}
}

func TestUninstall_DeregistersAfterStopAndBeforeUnitRemoval(t *testing.T) {
	calls := fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	p := paths(t)
	var got agent.Config
	var callsAtDeregister []string
	unitPresent := false
	deregisterFromGateway = func(_ context.Context, cfg agent.Config) error {
		got = cfg
		callsAtDeregister = append([]string(nil), *calls...)
		unitPresent = exists(p.unitPath)
		return nil
	}
	if err := runUninstall(nil); err != nil {
		t.Fatal(err)
	}
	if want := (agent.Config{DeviceID: "pc1", DeviceSecret: "s3cret", GatewayURL: "wss://gw.example/agent/ws", AgentVersion: version.Version}); !reflect.DeepEqual(got, want) {
		t.Errorf("cfg = %+v, want %+v", got, want)
	}
	if want := []string{"disable --now command-relay-agent.service"}; !reflect.DeepEqual(callsAtDeregister, want) {
		t.Errorf("systemctl calls before deregistering = %q, want %q", callsAtDeregister, want)
	}
	if !unitPresent {
		t.Error("the unit file was already gone when deregistering, so its settings could not have been read")
	}
}

func TestUninstall_ProceedsWhenDeregistrationFails(t *testing.T) {
	calls := fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	deregisterFromGateway = func(context.Context, agent.Config) error { return errors.New("gateway down") }
	if err := runUninstall(nil); err != nil {
		t.Fatalf("a failed deregistration must not fail uninstall: %v", err)
	}
	if exists(paths(t).unitPath) {
		t.Fatal("unit file was left behind")
	}
	if want := []string{"disable --now command-relay-agent.service", "daemon-reload"}; !reflect.DeepEqual(*calls, want) {
		t.Fatalf("calls = %q, want %q", *calls, want)
	}
}

func TestUninstall_SkipsDeregistrationWhenUnitLacksSettings(t *testing.T) {
	fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	p := paths(t)
	unit, _ := os.ReadFile(p.unitPath)
	var kept []string
	for _, line := range strings.Split(string(unit), "\n") {
		if !strings.Contains(line, "DEVICE_SECRET") {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(p.unitPath, []byte(strings.Join(kept, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	deregisterFromGateway = func(context.Context, agent.Config) error { called = true; return nil }
	if err := runUninstall(nil); err != nil {
		t.Fatal(err)
	}
	if called || exists(p.unitPath) {
		t.Fatalf("deregistration called = %v, unit still present = %v", called, exists(p.unitPath))
	}
}

func TestUninstall_PurgeDataRemovesStateDirAndBinaryOnly(t *testing.T) {
	fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	p := paths(t)
	state := stateDir(p.home, "")
	writeTree(t, state, "history.db", "logs/a.log")
	sibling := filepath.Join(p.binDir, "other-tool")
	writeTree(t, p.binDir, "other-tool")

	if err := runUninstall([]string{"--purge-data"}); err != nil {
		t.Fatal(err)
	}
	if exists(state) || exists(p.binPath) {
		t.Fatalf("state dir present = %v, binary present = %v", exists(state), exists(p.binPath))
	}
	if !exists(sibling) {
		t.Fatal("a sibling file in the shared bin directory was deleted")
	}
}

func TestUninstall_WithoutPurgeDataKeepsStateDirAndBinary(t *testing.T) {
	fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	p := paths(t)
	state := stateDir(p.home, "")
	writeTree(t, state, "history.db")
	if err := runUninstall(nil); err != nil {
		t.Fatal(err)
	}
	if !exists(state) || !exists(p.binPath) {
		t.Fatalf("state dir present = %v, binary present = %v", exists(state), exists(p.binPath))
	}
}

func TestUninstall_RejectsBadFlagBeforeTouchingAnything(t *testing.T) {
	calls := fakeManager(t, "")
	if err := runInstall(nil); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	if err := runUninstall([]string{"--bogus"}); err == nil || err.Error() != "flag provided but not defined: -bogus" {
		t.Fatalf("error = %v", err)
	}
	if len(*calls) != 0 || !exists(paths(t).unitPath) {
		t.Fatalf("calls = %q, unit present = %v", *calls, exists(paths(t).unitPath))
	}
}
