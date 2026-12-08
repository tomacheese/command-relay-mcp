package proto

import (
	"encoding/json"
	"testing"
)

func TestHostOverviewIsNotMutating(t *testing.T) {
	if IsMutatingMethod(MethodHostOverview) {
		t.Fatal("host.overview must not be a mutating method")
	}
}

func TestHostOverviewResultOmitsMissingFields(t *testing.T) {
	data, err := json.Marshal(HostOverviewResult{OS: "windows", Arch: "amd64"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got, want := string(data), `{"os":"windows","arch":"amd64"}`; got != want {
		t.Fatalf("minimal result = %s, want %s", got, want)
	}
}

func TestHostOverviewResultKeepsZeroUptime(t *testing.T) {
	zero := uint64(0)
	data, err := json.Marshal(HostOverviewResult{OS: "windows", Arch: "amd64", UptimeSeconds: &zero})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got, want := string(data), `{"os":"windows","arch":"amd64","uptime_seconds":0}`; got != want {
		t.Fatalf("result = %s, want %s", got, want)
	}
}
