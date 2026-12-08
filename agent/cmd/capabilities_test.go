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
	caps := buildCapabilities("linux", true, "", stubLookPath("docker"))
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
	unsupported := buildCapabilities("linux", false, "no landlock", stubLookPath())
	if unsupported.CommandRead || unsupported.SandboxUnavailableReason != "no landlock" {
		t.Fatalf("unsupported = %+v", unsupported)
	}
	supported := buildCapabilities("linux", true, "stale reason", stubLookPath())
	if !supported.CommandRead || supported.SandboxUnavailableReason != "" {
		t.Fatalf("supported = %+v", supported)
	}
}

func TestBuildCapabilitiesTmuxByPlatform(t *testing.T) {
	for _, tc := range []struct {
		goos string
		want bool
	}{{"windows", false}, {"linux", true}} {
		caps := buildCapabilities(tc.goos, true, "", stubLookPath("tmux", "docker"))
		if caps.Tmux == nil || *caps.Tmux != tc.want {
			t.Fatalf("%s: Tmux = %v, want %v", tc.goos, caps.Tmux, tc.want)
		}
		if caps.Docker == nil || !*caps.Docker {
			t.Fatalf("%s: Docker = %v, want true", tc.goos, caps.Docker)
		}
	}
}
