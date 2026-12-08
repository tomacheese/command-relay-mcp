package main

import "command-relay-mcp/internal/proto"

// buildCapabilities assembles the hello capabilities. Docker and tmux are
// looked up on PATH because the read-only tools run them by bare name.
// tmux is never reported on Windows: its handlers always return unsupported
// there, so a tmux.exe on PATH must not advertise it.
func buildCapabilities(goos string, sandboxSupported bool, sandboxReason string, lookPath func(string) (string, error)) proto.Capabilities {
	found := func(name string) *bool {
		_, err := lookPath(name)
		ok := err == nil
		return &ok
	}
	tmux := found("tmux")
	if goos == "windows" {
		*tmux = false
	}
	caps := proto.Capabilities{
		CommandExec: true, CommandRead: sandboxSupported, Process: true, Filesystem: true,
		Docker: found("docker"), Tmux: tmux,
	}
	if !sandboxSupported {
		caps.SandboxUnavailableReason = sandboxReason
	}
	return caps
}
