//go:build windows

package agent

import "testing"

func TestCollectHostWindowsReportsRealValues(t *testing.T) {
	var res HostOverviewResult
	collectHost(&res)

	if res.UptimeSeconds == nil || *res.UptimeSeconds < 0 {
		t.Errorf("UptimeSeconds = %v, want a non-negative value", res.UptimeSeconds)
	}
	if res.LoadAverage != nil {
		t.Errorf("LoadAverage = %+v, want nil on Windows", res.LoadAverage)
	}
	if res.Memory == nil || res.Memory.TotalBytes == 0 {
		t.Fatalf("Memory = %+v, want a non-zero total", res.Memory)
	}
	if res.Memory.AvailableBytes == nil || *res.Memory.AvailableBytes > res.Memory.TotalBytes {
		t.Errorf("Memory.AvailableBytes = %v, want a value not above the total %d", res.Memory.AvailableBytes, res.Memory.TotalBytes)
	}
	if len(res.Filesystems) == 0 {
		t.Fatal("Filesystems is empty, want at least one fixed drive")
	}
	for _, fs := range res.Filesystems {
		if fs.MountPoint == "" || fs.TotalBytes == 0 || fs.FreeBytes > fs.TotalBytes {
			t.Errorf("implausible filesystem %+v", fs)
		}
	}
}
