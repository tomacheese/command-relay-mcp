//go:build linux

package agent

import (
	"os"
	"runtime"
	"testing"
)

func TestPlatformHostOverviewLinuxReportsRealValues(t *testing.T) {
	if _, err := os.ReadFile("/proc/self/mountinfo"); err != nil {
		t.Skipf("/proc/self/mountinfo unreadable: %v", err)
	}
	res, rpcErr := platformHostOverview()
	if rpcErr != nil {
		t.Fatalf("platformHostOverview error: %+v", rpcErr)
	}

	if res.OS != runtime.GOOS || res.Arch != runtime.GOARCH {
		t.Errorf("OS/Arch = %q/%q, want %q/%q", res.OS, res.Arch, runtime.GOOS, runtime.GOARCH)
	}
	if res.UptimeSeconds == nil {
		t.Error("UptimeSeconds = nil, want a value")
	}
	if res.LoadAverage == nil {
		t.Error("LoadAverage = nil, want a value")
	}
	if res.Memory == nil || res.Memory.TotalBytes == 0 || res.Memory.AvailableBytes > res.Memory.TotalBytes {
		t.Fatalf("Memory = %+v, want a non-zero total and available <= total", res.Memory)
	}
	if len(res.Disks) == 0 {
		t.Fatal("Disks is empty, want at least one")
	}
	for _, d := range res.Disks {
		if d.Path == "" || d.TotalBytes == 0 || d.FreeBytes > d.TotalBytes {
			t.Errorf("implausible disk %+v", d)
		}
	}
	if data, err := os.ReadFile("/etc/os-release"); err == nil {
		wantName, wantVersion := parseOSRelease(string(data))
		if res.OSName != wantName || res.OSVersion != wantVersion {
			t.Errorf("OSName/OSVersion = %q/%q, want %q/%q from /etc/os-release", res.OSName, res.OSVersion, wantName, wantVersion)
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
