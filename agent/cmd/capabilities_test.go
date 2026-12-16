package main

import (
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

func stubLookPath(found ...string) func(string) (string, error) {
	return func(name string) (string, error) {
		for _, f := range found {
			if f == name {
				return "/usr/bin/" + name, nil
			}
		}
		return "", errors.New("not found")
	}
}

func TestBuildCapabilitiesReportsDockerAndTmuxFromLookPath(t *testing.T) {
	caps := buildCapabilities("linux", true, "", "", stubLookPath("docker"))
	if caps.Docker == nil || !*caps.Docker {
		t.Fatalf("Docker = %v, want true", caps.Docker)
	}
	if caps.Tmux == nil || *caps.Tmux {
		t.Fatalf("Tmux = %v, want false", caps.Tmux)
	}
	if !caps.CommandExec || !caps.Process || !caps.Filesystem || !caps.CommandRead {
		t.Fatalf("base capabilities wrong: %+v", caps)
	}
}

func TestBuildCapabilitiesReasonOnlyWhenSandboxUnsupported(t *testing.T) {
	unsupported := buildCapabilities("linux", false, "no landlock", "", stubLookPath())
	if unsupported.CommandRead || unsupported.SandboxUnavailableReason != "no landlock" {
		t.Fatalf("unsupported = %+v", unsupported)
	}
	supported := buildCapabilities("linux", true, "stale reason", "", stubLookPath())
	if !supported.CommandRead || supported.SandboxUnavailableReason != "" {
		t.Fatalf("supported = %+v", supported)
	}
}

func TestBuildCapabilitiesTmuxByPlatform(t *testing.T) {
	for _, tc := range []struct {
		goos string
		want bool
	}{{"windows", false}, {"linux", true}} {
		caps := buildCapabilities(tc.goos, true, "", "", stubLookPath("tmux", "docker"))
		if caps.Tmux == nil || *caps.Tmux != tc.want {
			t.Fatalf("%s: Tmux = %v, want %v", tc.goos, caps.Tmux, tc.want)
		}
		if caps.Docker == nil || !*caps.Docker {
			t.Fatalf("%s: Docker = %v, want true", tc.goos, caps.Docker)
		}
	}
}

var (
	gitTools    = []string{"git_status", "git_diff", "git_log"}
	dockerTools = []string{"docker_ps", "docker_inspect", "docker_logs", "docker_stats", "docker_compose_ls"}
	tmuxTools   = []string{"tmux_sessions", "tmux_panes", "tmux_capture", "tmux_wait", "tmux_send", "tmux_new_session", "tmux_kill_session"}
)

func wantTools(t *testing.T, got map[string]proto.ToolSupport, names []string, want proto.ToolSupport) {
	t.Helper()
	for _, name := range names {
		if got[name] != want {
			t.Errorf("Tools[%q] = %+v, want %+v", name, got[name], want)
		}
	}
}

func TestBuildCapabilitiesToolsLinuxWithEverything(t *testing.T) {
	caps := buildCapabilities("linux", true, "", "", stubLookPath("git", "docker", "tmux", "systemctl", "journalctl"))
	all := append(append(append([]string{"command_read", "systemd_status", "systemd_units", "systemd_timers", "journal_query", "device_update_check"}, gitTools...), dockerTools...), tmuxTools...)
	wantTools(t, caps.Tools, all, proto.ToolSupport{Supported: true})
	wantTools(t, caps.Tools, []string{"screen_capture"}, proto.ToolSupport{Reason: "screen_capture is not available on linux"})
	for _, name := range guiInputTools {
		wantTools(t, caps.Tools, []string{name}, proto.ToolSupport{Reason: name + " is not available on linux"})
	}
	if want := len(all) + 1 + len(guiInputTools); len(caps.Tools) != want {
		t.Fatalf("Tools has %d entries, want %d (every tool plus the unsupported screen and input tools): %+v", len(caps.Tools), want, caps.Tools)
	}
}

func TestBuildCapabilitiesToolsLinuxWithNothing(t *testing.T) {
	caps := buildCapabilities("linux", false, "", "dev build", stubLookPath())
	wantTools(t, caps.Tools, []string{"command_read"}, proto.ToolSupport{Reason: "command_read sandbox is not available"})
	wantTools(t, caps.Tools, gitTools, proto.ToolSupport{Reason: "git not found on PATH"})
	wantTools(t, caps.Tools, dockerTools, proto.ToolSupport{Reason: "docker not found on PATH"})
	wantTools(t, caps.Tools, tmuxTools, proto.ToolSupport{Reason: "tmux not found on PATH"})
	wantTools(t, caps.Tools, []string{"systemd_status", "systemd_units", "systemd_timers"}, proto.ToolSupport{Reason: "systemctl not found on PATH"})
	wantTools(t, caps.Tools, []string{"journal_query"}, proto.ToolSupport{Reason: "journalctl not found on PATH"})
	wantTools(t, caps.Tools, []string{"device_update_check"}, proto.ToolSupport{Reason: "auto-update is disabled: dev build"})
}

func TestBuildCapabilitiesScreenCapture(t *testing.T) {
	linux := buildCapabilities("linux", true, "", "", stubLookPath())
	wantTools(t, linux.Tools, []string{"screen_capture"}, proto.ToolSupport{Reason: "screen_capture is not available on linux"})

	oldReason, oldSystem := screenCaptureUnavailableReason, screenCaptureLocalSystem
	defer func() { screenCaptureUnavailableReason, screenCaptureLocalSystem = oldReason, oldSystem }()

	screenCaptureUnavailableReason = func() string { return "" }
	screenCaptureLocalSystem = func() bool { return true }
	system := buildCapabilities("windows", true, "", "", stubLookPath())
	wantTools(t, system.Tools, []string{"screen_capture"}, proto.ToolSupport{Supported: true})
	wantTools(t, system.Tools, guiInputTools, proto.ToolSupport{Supported: true, Reason: guiInputSecureDesktopLimit})

	screenCaptureLocalSystem = func() bool { return false }
	registered := buildCapabilities("windows", true, "", "", stubLookPath())
	wantTools(t, registered.Tools, []string{"screen_capture"}, proto.ToolSupport{
		Supported: true,
		Reason:    "normal desktop only: the secure desktop (lock screen, logon screen, UAC) is not captured when the Agent runs as a user account",
	})
	wantTools(t, registered.Tools, guiInputTools, proto.ToolSupport{Supported: true, Reason: "refused with a typed error while the secure desktop (lock screen, logon screen, UAC) is active; nothing is sent"})

	screenCaptureUnavailableReason = func() string {
		return "the screen and input helper is not registered: reinstall the service with --account user"
	}
	unregistered := buildCapabilities("windows", true, "", "", stubLookPath())
	wantTools(t, unregistered.Tools, []string{"screen_capture"}, proto.ToolSupport{Reason: "the screen and input helper is not registered: reinstall the service with --account user"})
	wantTools(t, unregistered.Tools, guiInputTools, proto.ToolSupport{Reason: "the screen and input helper is not registered: reinstall the service with --account user"})
}

func TestBuildCapabilitiesSystemdUnitsFollowsServiceEnumeration(t *testing.T) {
	old := serviceEnumerationUnavailableReason
	defer func() { serviceEnumerationUnavailableReason = old }()

	serviceEnumerationUnavailableReason = func() string { return "" }
	enumerable := buildCapabilities("windows", true, "", "", stubLookPath())
	wantTools(t, enumerable.Tools, []string{"systemd_status", "systemd_units"}, proto.ToolSupport{Supported: true})

	serviceEnumerationUnavailableReason = func() string { return "cannot enumerate services" }
	denied := buildCapabilities("windows", true, "", "", stubLookPath())
	wantTools(t, denied.Tools, []string{"systemd_status"}, proto.ToolSupport{Supported: true})
	wantTools(t, denied.Tools, []string{"systemd_units"}, proto.ToolSupport{Reason: "cannot enumerate services"})

	serviceEnumerationUnavailableReason = func() string {
		t.Fatal("the enumeration probe must not run for a non-Windows Agent")
		return ""
	}
	linux := buildCapabilities("linux", true, "", "", stubLookPath("systemctl"))
	wantTools(t, linux.Tools, []string{"systemd_status", "systemd_units"}, proto.ToolSupport{Supported: true})
}

func TestBuildCapabilitiesToolsWindows(t *testing.T) {
	old := serviceEnumerationUnavailableReason
	defer func() { serviceEnumerationUnavailableReason = old }()
	serviceEnumerationUnavailableReason = func() string { return "" }
	caps := buildCapabilities("windows", true, "", "", stubLookPath("git", "tmux"))
	wantTools(t, caps.Tools, tmuxTools, proto.ToolSupport{Reason: "tmux is not available on Windows"})
	wantTools(t, caps.Tools, []string{"systemd_status", "systemd_units"}, proto.ToolSupport{Supported: true})
	wantTools(t, caps.Tools, []string{"systemd_timers"}, proto.ToolSupport{Reason: "systemd timers are not available on Windows"})
	wantTools(t, caps.Tools, []string{"journal_query"}, proto.ToolSupport{Supported: true, Reason: "cursor and order oldest are not supported on Windows"})
	wantTools(t, caps.Tools, gitTools, proto.ToolSupport{Supported: true})
	wantTools(t, caps.Tools, dockerTools, proto.ToolSupport{Reason: "docker not found on PATH"})
}

func TestBuildCapabilitiesCommandReadToolFollowsSandbox(t *testing.T) {
	unsupported := buildCapabilities("linux", false, "no landlock", "", stubLookPath())
	if got := unsupported.Tools["command_read"]; got != (proto.ToolSupport{Reason: "no landlock"}) {
		t.Fatalf("unsupported command_read = %+v", got)
	}
	supported := buildCapabilities("linux", true, "stale reason", "", stubLookPath())
	if got := supported.Tools["command_read"]; got != (proto.ToolSupport{Supported: true}) {
		t.Fatalf("supported command_read = %+v", got)
	}
}
