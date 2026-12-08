package agent

import (
	"context"
	"runtime"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestWindowsOSName(t *testing.T) {
	tests := []struct {
		name        string
		build       uint32
		productType byte
		want        string
	}{
		{"windows 11 first build", 22000, verNTWorkstation, "Windows 11"},
		{"windows 11 24H2", 26100, verNTWorkstation, "Windows 11"},
		{"last windows 10 build before 11", 21999, verNTWorkstation, "Windows 10"},
		{"windows 10 22H2", 19045, verNTWorkstation, "Windows 10"},
		{"server shares build with windows 11", 26100, verNTServer, "Windows Server"},
		{"domain controller", 20348, verNTDomainController, "Windows Server"},
		{"unknown product type", 26100, 0, "Windows"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := windowsOSName(tt.build, tt.productType); got != tt.want {
				t.Fatalf("windowsOSName(%d, %d) = %q, want %q", tt.build, tt.productType, got, tt.want)
			}
		})
	}
}

func TestIsFixedDrive(t *testing.T) {
	// DRIVE_UNKNOWN, DRIVE_NO_ROOT_DIR, DRIVE_REMOVABLE, DRIVE_FIXED,
	// DRIVE_REMOTE, DRIVE_CDROM, DRIVE_RAMDISK.
	want := []bool{false, false, false, true, false, false, false}
	for driveType, wantFixed := range want {
		if got := isFixedDrive(uint32(driveType)); got != wantFixed {
			t.Errorf("isFixedDrive(%d) = %v, want %v", driveType, got, wantFixed)
		}
	}
}

func TestUptimeSeconds(t *testing.T) {
	for ms, want := range map[uint64]uint64{0: 0, 999: 0, 1000: 1, 90_061_500: 90_061} {
		if got := uptimeSeconds(ms); got != want {
			t.Errorf("uptimeSeconds(%d) = %d, want %d", ms, got, want)
		}
	}
}

func TestHostOverviewReturnsCollectorResult(t *testing.T) {
	old := collectHostOverview
	t.Cleanup(func() { collectHostOverview = old })
	want := proto.HostOverviewResult{OS: "windows", Arch: "amd64", OSName: "Windows 11"}
	collectHostOverview = func() (proto.HostOverviewResult, *proto.RPCError) { return want, nil }

	got, rpcErr := NewHostHandlers().Overview(context.Background(), nil)
	if rpcErr != nil {
		t.Fatalf("Overview error: %+v", rpcErr)
	}
	if got.(proto.HostOverviewResult).OSName != want.OSName {
		t.Fatalf("Overview = %+v, want %+v", got, want)
	}
}

func TestHostOverviewIsUnsupportedOffWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has a real collector")
	}
	_, rpcErr := NewHostHandlers().Overview(context.Background(), nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported {
		t.Fatalf("Overview error = %+v, want code %q", rpcErr, proto.ErrUnsupported)
	}
}
