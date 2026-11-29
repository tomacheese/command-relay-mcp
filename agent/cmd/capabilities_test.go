package main

import (
	"errors"
	"testing"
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
	caps := buildCapabilities(true, "", stubLookPath("docker"))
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
	unsupported := buildCapabilities(false, "no landlock", stubLookPath())
	if unsupported.CommandRead || unsupported.SandboxUnavailableReason != "no landlock" {
		t.Fatalf("unsupported = %+v", unsupported)
	}
	supported := buildCapabilities(true, "stale reason", stubLookPath())
	if !supported.CommandRead || supported.SandboxUnavailableReason != "" {
		t.Fatalf("supported = %+v", supported)
	}
}
