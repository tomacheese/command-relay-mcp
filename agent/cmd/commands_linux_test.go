//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeManager replaces the systemd user manager and returns the recorded
// systemctl calls; failOn makes the call whose joined args equal it fail.
func fakeManager(t *testing.T, failOn string) *[]string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("DEVICE_ID", "pc1")
	t.Setenv("DEVICE_SECRET", "s3cret")
	t.Setenv("GATEWAY_URL", "wss://gw.example/agent/ws")
	var calls []string
	origRun, origLook, origLinger := runSystemctl, lookPath, lingerDisabled
	t.Cleanup(func() { runSystemctl, lookPath, lingerDisabled = origRun, origLook, origLinger })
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
