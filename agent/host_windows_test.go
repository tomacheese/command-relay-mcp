package agent

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPlatformHostOverviewOnWindows(t *testing.T) {
	result, rpcErr := platformHostOverview()
	if rpcErr != nil {
		t.Fatalf("platformHostOverview error: %+v", rpcErr)
	}
	version := windows.RtlGetVersion()
	wantVersion := fmt.Sprintf("%d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber)
	if result.OSVersion != wantVersion {
		t.Errorf("OSVersion = %q, want %q", result.OSVersion, wantVersion)
	}
	if want := windowsOSName(version.BuildNumber, version.ProductType); result.OSName != want {
		t.Errorf("OSName = %q, want %q", result.OSName, want)
	}
	if result.UptimeSeconds == nil || *result.UptimeSeconds == 0 {
		t.Errorf("UptimeSeconds = %v, want a positive value", result.UptimeSeconds)
	}
	if result.Memory == nil || result.Memory.AvailableBytes == 0 || result.Memory.TotalBytes < result.Memory.AvailableBytes {
		t.Errorf("Memory = %+v, want 0 < available <= total", result.Memory)
	}

	systemDrive := os.Getenv("SystemDrive") + `\`
	found := false
	for _, disk := range result.Disks {
		if disk.TotalBytes < disk.FreeBytes {
			t.Errorf("disk %s total %d < free %d", disk.Path, disk.TotalBytes, disk.FreeBytes)
		}
		if disk.Path == systemDrive {
			found = true
		}
	}
	if !found {
		t.Errorf("Disks = %+v, want an entry for %s", result.Disks, systemDrive)
	}
}
