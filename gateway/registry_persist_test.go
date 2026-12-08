package gateway

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func TestPersistentRegistry_SecondRegistryListsPreviousDevicesOffline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	now, advance := fakeClock(time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC))
	reg.now = now
	yes, no := true, false
	conn := &AgentConn{
		deviceID: "pine", os: "linux", arch: "amd64", agentVersion: "v1.2.3",
		capabilities: proto.Capabilities{CommandRead: false, Docker: &yes, Tmux: &no, SandboxUnavailableReason: "no landlock"},
	}
	reg.Register(conn)
	advance(time.Hour)
	reg.Unregister(conn)
	disconnectedAt := now()

	second, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	list := second.List()
	if len(list) != 1 {
		t.Fatalf("List = %+v, want the persisted device", list)
	}
	got := list[0]
	if got.DeviceID != "pine" || got.Connected || !got.LastSeenAt.Equal(disconnectedAt) {
		t.Fatalf("reloaded entry = %+v, want pine offline last seen %v", got, disconnectedAt)
	}
	if got.OS != "linux" || got.Arch != "amd64" || got.AgentVersion != "v1.2.3" || got.Capabilities.SandboxUnavailableReason != "no landlock" ||
		got.Capabilities.Docker == nil || !*got.Capabilities.Docker || got.Capabilities.Tmux == nil || *got.Capabilities.Tmux {
		t.Fatalf("reloaded entry lost hello data: %+v", got)
	}
}

func TestPersistentRegistry_ToolsRoundTripAndOldFileReadsAsNotReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	old := `{"devices":[{"device_id":"legacy","os":"linux","arch":"amd64","agent_version":"v1.0.0","capabilities":{"command_read":true,"command_exec":true,"process":true,"filesystem":true},"last_seen_at":"2026-11-30T01:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("an older registry file must stay readable: %v", err)
	}
	list := reg.List()
	if len(list) != 1 || list[0].Capabilities.Tools != nil {
		t.Fatalf("List = %+v, want the legacy device with Tools not reported", list)
	}

	want := map[string]proto.ToolSupport{"tmux_send": {Reason: "tmux not found on PATH"}, "git_log": {Supported: true}}
	reg.Register(&AgentConn{deviceID: "pine", os: "linux", arch: "amd64", capabilities: proto.Capabilities{Tools: want}})

	second, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, d := range second.List() {
		if d.DeviceID != "pine" {
			continue
		}
		got := d.Capabilities.Tools
		if len(got) != len(want) || got["tmux_send"] != want["tmux_send"] || got["git_log"] != want["git_log"] {
			t.Fatalf("reloaded Tools = %+v, want %+v", got, want)
		}
		return
	}
	t.Fatal("pine not found after reload")
}

func TestPersistentRegistry_LoadBoundsOversizedTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	long := strings.Repeat("r", proto.MaxUpdateTextBytes+5)
	file := `{"devices":[{"device_id":"pine","capabilities":{"tools":{"docker_ps":{"supported":false,"reason":"` + long + `"},"":{"supported":true}}},"last_seen_at":"2026-11-30T01:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	got := reg.List()[0].Capabilities.Tools
	if len(got) != 1 || got["docker_ps"].Reason != strings.Repeat("r", proto.MaxUpdateTextBytes) {
		t.Fatalf("Tools = %+v, want one docker_ps entry with its reason cut", got)
	}
}

func TestPersistentRegistry_MissingFileIsEmptyAndCreatedWithOwnerOnlyMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatalf("NewPersistentRegistry: %v", err)
	}
	if got := reg.List(); len(got) != 0 {
		t.Fatalf("List = %+v, want empty", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("registry file not created: %v", err)
	}
	if string(data) != `{"devices":[]}` {
		t.Fatalf("initial file = %s, want {\"devices\":[]}", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
		}
	}
}

func TestPersistentRegistry_FileNeverContainsDeviceSecret(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	reg.Register(&AgentConn{deviceID: "pine"})

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "secret") {
		t.Fatalf("registry file mentions a secret: %s", data)
	}
}

func TestPersistentRegistry_RejectsUnreadableContentNamingThePath(t *testing.T) {
	cases := map[string]string{
		"invalid json":    `{"devices":[`,
		"empty device_id": `{"devices":[{"device_id":""}]}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "devices.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := NewPersistentRegistry(path)
			if err == nil {
				t.Fatal("NewPersistentRegistry accepted a bad file")
			}
			if !strings.Contains(err.Error(), path) {
				t.Fatalf("error %q does not name the path %q", err, path)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || string(after) != content {
				t.Fatalf("bad file was modified: %q (%v)", after, readErr)
			}
		})
	}
}

func TestPersistentRegistry_UnwritableDirectoryFailsAtStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "devices.json")
	_, err := NewPersistentRegistry(path)
	if err == nil {
		t.Fatal("NewPersistentRegistry succeeded for a nonexistent directory")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("error %q does not name the path %q", err, path)
	}
}

func TestPersistentRegistry_ReadOnlyDirectoryFailsAtStartup(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions are not enforced for this user")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	path := filepath.Join(dir, "devices.json")

	_, err := NewPersistentRegistry(path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want an error naming %q", err, path)
	}
}

func TestRegistry_MemoryOnlyCreatesNoFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	reg := NewRegistry()
	conn := &AgentConn{deviceID: "pine"}
	reg.Register(conn)
	reg.Unregister(conn)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("memory-only registry created files: %v", entries)
	}
}

func TestPersistentRegistry_SlowWriteDoesNotBlockGetOrList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	reg.persist.writeFile = func(string, []byte) error {
		close(started)
		<-release
		return nil
	}

	registered := make(chan struct{})
	go func() {
		reg.Register(&AgentConn{deviceID: "pine"})
		close(registered)
	}()
	<-started

	done := make(chan struct{})
	go func() {
		reg.Get("pine")
		reg.List()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Get/List blocked behind a slow registry file write")
	}
	close(release)
	<-registered
}

func TestPersistentRegistry_WriteFailureIsNotReturnedToCallers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	reg.persist.writeFile = func(string, []byte) error { return os.ErrPermission }

	conn := &AgentConn{deviceID: "pine"}
	reg.Register(conn)
	if _, ok := reg.Get("pine"); !ok {
		t.Fatal("a failed registry write must not drop the connection")
	}
}

func TestPersistentRegistry_FileReflectsLatestEvent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "devices.json")
	reg, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	conn := &AgentConn{deviceID: "pine"}
	reg.Register(conn)
	reg.Unregister(conn)

	second, err := NewPersistentRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.List(); len(got) != 1 || got[0].Connected {
		t.Fatalf("List = %+v, want pine offline from the newest write", got)
	}
}
