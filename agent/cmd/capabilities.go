package main

import (
	"command-relay-mcp/agent"
	"command-relay-mcp/internal/proto"
)

// screenCaptureUnavailableReason is a variable so tests can simulate a
// Windows Agent with or without a capture path (LocalSystem, or a user account
// whose capture helper is registered) on any host.
var screenCaptureUnavailableReason = agent.ScreenCaptureUnavailableReason

// screenCaptureLocalSystem is a variable for the same reason; only a
// LocalSystem Agent also captures the secure desktop.
var screenCaptureLocalSystem = agent.ScreenCaptureIsLocalSystem

// serviceEnumerationUnavailableReason is a variable so tests can simulate a
// Windows account that may not enumerate services on any host.
var serviceEnumerationUnavailableReason = agent.ServiceEnumerationUnavailableReason

// guiInputTools are the window and input tools. They share the screen helper,
// so their support follows the screen_capture facts.
var guiInputTools = []string{"window_list", "window_focus", "keyboard_send", "mouse_click"}

const guiInputSecureDesktopLimit = "refused with a typed error while the secure desktop (lock screen, logon screen, UAC) is active; nothing is sent"

const screenCaptureUserAccountLimit = "normal desktop only: the secure desktop (lock screen, logon screen, UAC) is not captured when the Agent runs as a user account"

// detectDockerTmux looks docker and tmux up on PATH because the read-only
// tools run them by bare name. tmux is never reported on Windows: its handlers
// always return unsupported there, so a tmux.exe on PATH must not advertise it.
func detectDockerTmux(goos string, lookPath func(string) (string, error)) (docker, tmux *bool) {
	found := func(name string) *bool {
		_, err := lookPath(name)
		ok := err == nil
		return &ok
	}
	tmux = found("tmux")
	if goos == "windows" {
		*tmux = false
	}
	return found("docker"), tmux
}

// buildCapabilities assembles the hello capabilities.
// updateDisabledReason is empty when auto-update is on.
func buildCapabilities(goos string, sandboxSupported bool, sandboxReason, updateDisabledReason string, lookPath func(string) (string, error)) proto.Capabilities {
	docker, tmux := detectDockerTmux(goos, lookPath)
	caps := proto.Capabilities{
		CommandExec: true, CommandRead: sandboxSupported, Process: true, Filesystem: true,
		Docker: docker, Tmux: tmux,
		Tools: buildToolSupport(goos, sandboxSupported, sandboxReason, updateDisabledReason, lookPath),
	}
	if !sandboxSupported {
		caps.SandboxUnavailableReason = sandboxReason
	}
	return caps
}

// buildToolSupport lists only the tools whose support depends on the device.
func buildToolSupport(goos string, sandboxSupported bool, sandboxReason, updateDisabledReason string, lookPath func(string) (string, error)) map[string]proto.ToolSupport {
	windows := goos == "windows"
	tools := map[string]proto.ToolSupport{}
	set := func(support proto.ToolSupport, names ...string) {
		for _, name := range names {
			tools[name] = support
		}
	}
	onPath := func(binary string) proto.ToolSupport {
		if _, err := lookPath(binary); err != nil {
			return proto.ToolSupport{Reason: binary + " not found on PATH"}
		}
		return proto.ToolSupport{Supported: true}
	}

	if sandboxSupported {
		set(proto.ToolSupport{Supported: true}, "command_read")
	} else if sandboxReason != "" {
		set(proto.ToolSupport{Reason: sandboxReason}, "command_read")
	} else {
		set(proto.ToolSupport{Reason: "command_read sandbox is not available"}, "command_read")
	}
	set(onPath("git"), "git_status", "git_diff", "git_log")
	set(onPath("docker"), "docker_ps", "docker_inspect", "docker_logs", "docker_stats", "docker_compose_ls")

	tmuxNames := []string{"tmux_sessions", "tmux_panes", "tmux_capture", "tmux_wait", "tmux_send", "tmux_new_session", "tmux_kill_session"}
	if windows {
		set(proto.ToolSupport{Reason: "tmux is not available on Windows"}, tmuxNames...)
		// The Windows Agent answers these from the Service Control Manager and the Event Log; systemd_timers has no Windows counterpart here.
		set(proto.ToolSupport{Supported: true}, "systemd_status")
		if reason := serviceEnumerationUnavailableReason(); reason != "" {
			set(proto.ToolSupport{Reason: reason}, "systemd_units")
		} else {
			set(proto.ToolSupport{Supported: true}, "systemd_units")
		}
		set(proto.ToolSupport{Reason: "systemd timers are not available on Windows"}, "systemd_timers")
		set(proto.ToolSupport{Supported: true, Reason: "cursor and order oldest are not supported on Windows"}, "journal_query")
	} else {
		set(onPath("tmux"), tmuxNames...)
		set(onPath("systemctl"), "systemd_status", "systemd_units", "systemd_timers")
		set(onPath("journalctl"), "journal_query")
	}

	if windows {
		switch reason := screenCaptureUnavailableReason(); {
		case reason != "":
			set(proto.ToolSupport{Reason: reason}, append([]string{"screen_capture"}, guiInputTools...)...)
		case screenCaptureLocalSystem():
			set(proto.ToolSupport{Supported: true}, "screen_capture")
			set(proto.ToolSupport{Supported: true, Reason: guiInputSecureDesktopLimit}, guiInputTools...)
		default:
			set(proto.ToolSupport{Supported: true, Reason: screenCaptureUserAccountLimit}, "screen_capture")
			set(proto.ToolSupport{Supported: true, Reason: guiInputSecureDesktopLimit}, guiInputTools...)
		}
	} else {
		for _, name := range append([]string{"screen_capture"}, guiInputTools...) {
			set(proto.ToolSupport{Reason: name + " is not available on " + goos}, name)
		}
	}

	if updateDisabledReason == "" {
		set(proto.ToolSupport{Supported: true}, "device_update_check")
	} else {
		set(proto.ToolSupport{Reason: "auto-update is disabled: " + updateDisabledReason}, "device_update_check")
	}
	return tools
}
