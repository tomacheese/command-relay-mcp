//go:build linux

package agent

import (
	"os"
	"testing"
)

func TestCollectHostLinuxReportsRealValues(t *testing.T) {
	if _, err := os.ReadFile("/proc/self/mountinfo"); err != nil {
		t.Skipf("/proc/self/mountinfo unreadable: %v", err)
	}
	var res HostOverviewResult
	collectHost(&res)

	if res.UptimeSeconds == nil || *res.UptimeSeconds < 0 {
		t.Errorf("UptimeSeconds = %v, want a non-negative value", res.UptimeSeconds)
	}
	if res.LoadAverage == nil {
		t.Error("LoadAverage = nil, want a value")
	}
	if res.Memory == nil || res.Memory.TotalBytes == 0 {
		t.Fatalf("Memory = %+v, want a non-zero total", res.Memory)
	}
	if res.Memory.AvailableBytes == nil {
		t.Error("Memory.AvailableBytes = nil, want a value on a kernel with MemAvailable")
	}
	if len(res.Filesystems) == 0 {
		t.Fatal("Filesystems is empty, want at least one")
	}
	for _, fs := range res.Filesystems {
		if fs.MountPoint == "" || fs.TotalBytes == 0 || fs.FreeBytes > fs.TotalBytes {
			t.Errorf("implausible filesystem %+v", fs)
		}
	}
}

func TestStatfsLinuxRootHasCapacity(t *testing.T) {
	st, err := statfsLinux("/")
	if err != nil {
		t.Fatal(err)
	}
	if st.Total == 0 || st.Free > st.Total {
		t.Fatalf("statfsLinux(/) = %+v, want non-zero total and free <= total", st)
	}
}
