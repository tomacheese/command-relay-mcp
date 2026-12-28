package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/deploy/systemd"
	"command-relay-mcp/internal/version"
)

func TestParseUninstallFlags(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    uninstallOptions
		wantErr string
	}{
		{"defaults", nil, uninstallOptions{}, ""},
		{"purge", []string{"--purge-data"}, uninstallOptions{PurgeData: true}, ""},
		{"stray argument", []string{"extra"}, uninstallOptions{}, `unexpected argument "extra"`},
		{"unknown flag", []string{"--bogus"}, uninstallOptions{}, "flag provided but not defined: -bogus"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseUninstallFlags(c.args)
			if c.wantErr != "" {
				if err == nil || err.Error() != c.wantErr {
					t.Fatalf("error = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

func TestParseUnitEnv_ReversesRenderUnitEscaping(t *testing.T) {
	values := map[string]string{
		"DEVICE_ID":     "pc 1",
		"DEVICE_SECRET": `a\b"c%d e`,
		"GATEWAY_URL":   "wss://gw.example/agent/ws?x=%41",
	}
	var environ []string
	for k, v := range values {
		environ = append(environ, k+"="+v)
	}
	unit, err := renderUnit(systemd.Unit, environ)
	if err != nil {
		t.Fatal(err)
	}
	got := parseUnitEnv(unit)
	for k, want := range values {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	if want := "%S/command-relay-agent/history.db"; got["HISTORY_DB_PATH"] != want {
		t.Errorf("HISTORY_DB_PATH = %q, want the unquoted template default %q", got["HISTORY_DB_PATH"], want)
	}
}

func TestStateDir(t *testing.T) {
	home, xdg := filepath.Join(t.TempDir(), "home"), filepath.Join(t.TempDir(), "xdg-state")
	if got, want := stateDir(home, ""), filepath.Join(home, ".local", "state", "command-relay-agent"); got != want {
		t.Errorf("default = %q, want %q", got, want)
	}
	if got, want := stateDir(home, xdg), filepath.Join(xdg, "command-relay-agent"); got != want {
		t.Errorf("absolute XDG_STATE_HOME = %q, want %q", got, want)
	}
	if got, want := stateDir(home, "relative"), filepath.Join(home, ".local", "state", "command-relay-agent"); got != want {
		t.Errorf("relative XDG_STATE_HOME = %q, want it ignored: %q", got, want)
	}
}

func writeTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRemoveTree_DeletesNestedTreeAndMissingIsSuccess(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	writeTree(t, dir, "history.db", "logs/agent.log", "logs/old/a.log")
	kept, err := removeTree(dir, "")
	if err != nil || kept {
		t.Fatalf("kept=%v err=%v", kept, err)
	}
	if exists(dir) {
		t.Fatal("directory survived")
	}
	if kept, err := removeTree(dir, ""); err != nil || kept {
		t.Fatalf("missing dir: kept=%v err=%v", kept, err)
	}
}

func TestRemoveTree_KeepsTheRunningFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "install")
	writeTree(t, dir, "agent.exe", "agent.exe.old", "sub/leftover")
	kept, err := removeTree(dir, filepath.Join(dir, "agent.exe"))
	if err != nil || !kept {
		t.Fatalf("kept=%v err=%v", kept, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "agent.exe" {
		t.Fatalf("left over: %v", entries)
	}
}

func TestRemoveTree_ReportsDeletionFailureWithPath(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("directory permission bits do not block deletion here")
	}
	dir := filepath.Join(t.TempDir(), "data")
	writeTree(t, dir, "locked/file")
	if err := os.Chmod(filepath.Join(dir, "locked"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "locked"), 0o755) })
	if _, err := removeTree(dir, ""); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "locked", "file")) {
		t.Fatalf("error = %v, want it to name the file that could not be deleted", err)
	}
}

func stubDeregister(t *testing.T, fn func(ctx context.Context, cfg agent.Config) error) {
	t.Helper()
	orig := deregisterFromGateway
	t.Cleanup(func() { deregisterFromGateway = orig })
	deregisterFromGateway = fn
}

func TestDeregisterDevice_PassesSettingsAndReportsSuccess(t *testing.T) {
	var got agent.Config
	var hadDeadline bool
	stubDeregister(t, func(ctx context.Context, cfg agent.Config) error {
		got = cfg
		deadline, ok := ctx.Deadline()
		hadDeadline = ok && time.Until(deadline) <= agent.DeregisterTimeout
		return nil
	})
	var out, errOut bytes.Buffer
	deregisterDevice(map[string]string{"DEVICE_ID": "pc1", "DEVICE_SECRET": "s3cret", "GATEWAY_URL": "wss://gw/agent/ws"}, &out, &errOut)
	if want := (agent.Config{DeviceID: "pc1", DeviceSecret: "s3cret", GatewayURL: "wss://gw/agent/ws", AgentVersion: version.Version}); !reflect.DeepEqual(got, want) {
		t.Errorf("cfg = %+v, want %+v", got, want)
	}
	if !hadDeadline {
		t.Error("the call was not bound by agent.DeregisterTimeout")
	}
	if out.String() != "removed the device from the Gateway\n" || errOut.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q", out.String(), errOut.String())
	}
}

func TestDeregisterDevice_FailureOnlyWarns(t *testing.T) {
	stubDeregister(t, func(context.Context, agent.Config) error { return errors.New("dial refused") })
	var out, errOut bytes.Buffer
	deregisterDevice(map[string]string{"DEVICE_ID": "pc1", "DEVICE_SECRET": "s3cret", "GATEWAY_URL": "wss://gw/agent/ws"}, &out, &errOut)
	want := "warning: could not remove the device from the Gateway (dial refused); the Gateway may keep listing it as an offline device\n"
	if errOut.String() != want || out.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q, want stderr %q", out.String(), errOut.String(), want)
	}
	if strings.Contains(errOut.String(), "s3cret") {
		t.Error("the warning leaks the secret")
	}
}

func TestDeregisterDevice_MissingSettingSkipsTheCall(t *testing.T) {
	called := false
	stubDeregister(t, func(context.Context, agent.Config) error { called = true; return nil })
	var out, errOut bytes.Buffer
	deregisterDevice(map[string]string{"DEVICE_ID": "pc1", "GATEWAY_URL": "wss://gw/agent/ws"}, &out, &errOut)
	if called {
		t.Fatal("deregistered without a secret")
	}
	want := "warning: could not remove the device from the Gateway (DEVICE_SECRET is not stored for the installed service); the Gateway may keep listing it as an offline device\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestDeregisterDevice_FirstGatewayFailureDoesNotSkipTheSecond(t *testing.T) {
	var called []string
	stubDeregister(t, func(_ context.Context, cfg agent.Config) error {
		called = append(called, cfg.GatewayURL+" "+cfg.DeviceSecret)
		if len(called) == 1 {
			return errors.New("dial refused")
		}
		return nil
	})
	var out, errOut bytes.Buffer
	deregisterDevice(map[string]string{
		"DEVICE_ID": "pc1", "DEVICE_SECRET": "s3cret", "GATEWAY_URL": "wss://a/agent/ws",
		"DEVICE_SECRET_2": "0ther", "GATEWAY_URL_2": "wss://b/agent/ws",
	}, &out, &errOut)
	if want := []string{"wss://a/agent/ws s3cret", "wss://b/agent/ws 0ther"}; !reflect.DeepEqual(called, want) {
		t.Errorf("called = %q, want %q", called, want)
	}
	if want := "removed the device from the Gateway wss://b/agent/ws\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	want := "warning: could not remove the device from the Gateway wss://a/agent/ws (dial refused); the Gateway may keep listing it as an offline device\n"
	if errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
}

func TestRemoveTree_RemovesASymlinkedDirectoryWithoutFollowingIt(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	writeTree(t, outside, "precious.txt")
	link := filepath.Join(t.TempDir(), "data")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := removeTree(link, ""); err != nil {
		t.Fatal(err)
	}
	if exists(link) {
		t.Fatal("the link survived")
	}
	if !exists(filepath.Join(outside, "precious.txt")) {
		t.Fatal("the link target's contents were deleted")
	}
}

func TestRemoveTree_FailureListsOnlyTheFailedEntry(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("directory permission bits do not block deletion here")
	}
	dir := filepath.Join(t.TempDir(), "data")
	writeTree(t, dir, "locked/file")
	if err := os.Chmod(filepath.Join(dir, "locked"), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(dir, "locked"), 0o755) })
	_, err := removeTree(dir, "")
	if err == nil || strings.Contains(err.Error(), "directory not empty") {
		t.Fatalf("error = %v, want only the failed file, not a not-empty error per ancestor", err)
	}
}
