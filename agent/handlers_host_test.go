package agent

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestHostOverviewOmitsUnknownFields(t *testing.T) {
	data, err := json.Marshal(HostOverviewResult{OS: "plan9", Arch: "mips"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), `{"os":"plan9","arch":"mips"}`; got != want {
		t.Fatalf("JSON = %s, want %s", got, want)
	}
}

func TestHostOverviewKeepsRealZeroUptime(t *testing.T) {
	zero := int64(0)
	data, err := json.Marshal(HostOverviewResult{OS: "linux", Arch: "amd64", UptimeSeconds: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), `{"os":"linux","arch":"amd64","uptime_seconds":0}`; got != want {
		t.Fatalf("JSON = %s, want %s", got, want)
	}
}

func TestHostOverviewReportsAvailabilityAndPlatform(t *testing.T) {
	yes, no := true, false
	h := NewHostHandlers(func() (*bool, *bool) { return &yes, &no })
	out, rpcErr := h.Overview(context.Background(), nil)
	if rpcErr != nil {
		t.Fatalf("Overview: %+v", rpcErr)
	}
	res := out.(HostOverviewResult)
	if res.OS != runtime.GOOS || res.Arch != runtime.GOARCH {
		t.Fatalf("OS/Arch = %q/%q, want %q/%q", res.OS, res.Arch, runtime.GOOS, runtime.GOARCH)
	}
	if res.Docker == nil || !*res.Docker || res.Tmux == nil || *res.Tmux {
		t.Fatalf("Docker/Tmux = %v/%v, want true/false", res.Docker, res.Tmux)
	}
}

func TestHostOverviewNilAvailabilityLeavesFlagsUnset(t *testing.T) {
	out, rpcErr := NewHostHandlers(nil).Overview(context.Background(), nil)
	if rpcErr != nil {
		t.Fatalf("Overview: %+v", rpcErr)
	}
	res := out.(HostOverviewResult)
	if res.Docker != nil || res.Tmux != nil {
		t.Fatalf("Docker/Tmux = %v/%v, want nil/nil", res.Docker, res.Tmux)
	}
}

func TestHostOverviewMethodIsNotMutating(t *testing.T) {
	if proto.IsMutatingMethod(proto.MethodHostOverview) {
		t.Fatal("host.overview is registered as mutating")
	}
}
