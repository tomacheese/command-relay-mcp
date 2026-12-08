package agent

import (
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func lowerHostFSTimeout(t *testing.T) {
	t.Helper()
	old := hostFSTimeout
	hostFSTimeout = 100 * time.Millisecond
	t.Cleanup(func() { hostFSTimeout = old })
}

func waitNotInFlight(t *testing.T, mountPoint string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		hostFSMu.Lock()
		_, busy := hostFSInFlight[mountPoint]
		hostFSMu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("probe of %q still in flight after 2s", mountPoint)
}

func TestCollectFilesystemsReturnsSortedResultsWithMountTableType(t *testing.T) {
	entries := []mountEntry{
		{Device: "1:1", MountPoint: "/fs-sorted/b", FSType: "ext4"},
		{Device: "1:2", MountPoint: "/fs-sorted/a", FSType: "xfs"},
	}
	stat := func(mp string) (fsStat, error) {
		if mp == "/fs-sorted/a" {
			return fsStat{Total: 100, Free: 40}, nil
		}
		return fsStat{Total: 200, Free: 50}, nil
	}
	got, incomplete := collectFilesystems(entries, stat)
	want := []proto.HostDisk{
		{Path: "/fs-sorted/a", FSType: "xfs", TotalBytes: 100, FreeBytes: 40},
		{Path: "/fs-sorted/b", FSType: "ext4", TotalBytes: 200, FreeBytes: 50},
	}
	if incomplete || !reflect.DeepEqual(got, want) {
		t.Fatalf("collectFilesystems = %+v incomplete=%v, want %+v incomplete=false", got, incomplete, want)
	}
}

func TestCollectFilesystemsDropsErrorsAndZeroCapacityWithoutIncomplete(t *testing.T) {
	entries := []mountEntry{
		{Device: "2:1", MountPoint: "/fs-drop/ok", FSType: "ext4"},
		{Device: "2:2", MountPoint: "/fs-drop/err", FSType: "ext4"},
		{Device: "2:3", MountPoint: "/fs-drop/zero", FSType: "ext4"},
	}
	stat := func(mp string) (fsStat, error) {
		switch mp {
		case "/fs-drop/err":
			return fsStat{}, errors.New("permission denied")
		case "/fs-drop/zero":
			return fsStat{}, nil
		}
		return fsStat{Total: 10, Free: 5}, nil
	}
	got, incomplete := collectFilesystems(entries, stat)
	want := []proto.HostDisk{{Path: "/fs-drop/ok", FSType: "ext4", TotalBytes: 10, FreeBytes: 5}}
	if incomplete || !reflect.DeepEqual(got, want) {
		t.Fatalf("collectFilesystems = %+v incomplete=%v, want %+v incomplete=false", got, incomplete, want)
	}
}

// A probe finishing right at the deadline may be reported or not, but a disk
// must never go missing without disks_incomplete saying so.
func TestCollectFilesystemsNeverDropsADiskSilentlyAtTheDeadline(t *testing.T) {
	old := hostFSTimeout
	hostFSTimeout = 50 * time.Millisecond
	t.Cleanup(func() { hostFSTimeout = old })
	stat := func(string) (fsStat, error) {
		time.Sleep(hostFSTimeout - 2*time.Millisecond)
		return fsStat{Total: 10, Free: 5}, nil
	}
	entries := make([]mountEntry, 40)
	for i := range entries {
		entries[i] = mountEntry{Device: fmt.Sprintf("9:%d", i), MountPoint: fmt.Sprintf("/fs-edge/%02d", i), FSType: "ext4"}
	}

	got, incomplete := collectFilesystems(entries, stat)
	if len(got) != len(entries) && !incomplete {
		t.Fatalf("returned %d of %d disks without reporting incomplete", len(got), len(entries))
	}
	for _, e := range entries {
		waitNotInFlight(t, e.MountPoint)
	}
}

func TestCollectFilesystemsBlockedMountDoesNotHoldBackOthersOrPileUp(t *testing.T) {
	lowerHostFSTimeout(t)
	release := make(chan struct{})
	var deadCalls atomic.Int32
	stat := func(mp string) (fsStat, error) {
		if mp == "/fs-block/dead" {
			deadCalls.Add(1)
			<-release
			return fsStat{Total: 1, Free: 1}, nil
		}
		return fsStat{Total: 10, Free: 5}, nil
	}
	entries := []mountEntry{
		{Device: "3:1", MountPoint: "/fs-block/dead", FSType: "nfs"},
		{Device: "3:2", MountPoint: "/fs-block/live", FSType: "ext4"},
	}
	liveOnly := []proto.HostDisk{{Path: "/fs-block/live", FSType: "ext4", TotalBytes: 10, FreeBytes: 5}}

	start := time.Now()
	got, incomplete := collectFilesystems(entries, stat)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("collectFilesystems took %v with a blocked mount, want under 1s", elapsed)
	}
	if !incomplete || !reflect.DeepEqual(got, liveOnly) {
		t.Fatalf("first call = %+v incomplete=%v, want %+v incomplete=true", got, incomplete, liveOnly)
	}

	got, incomplete = collectFilesystems(entries, stat)
	if !incomplete || !reflect.DeepEqual(got, liveOnly) {
		t.Fatalf("second call = %+v incomplete=%v, want %+v incomplete=true", got, incomplete, liveOnly)
	}
	if n := deadCalls.Load(); n != 1 {
		t.Fatalf("blocked mount probed %d times while still in flight, want 1", n)
	}

	close(release)
	waitNotInFlight(t, "/fs-block/dead")
	got, incomplete = collectFilesystems(entries, stat)
	if incomplete || len(got) != 2 {
		t.Fatalf("third call = %+v incomplete=%v, want both mounts and incomplete=false", got, incomplete)
	}
	if n := deadCalls.Load(); n != 2 {
		t.Fatalf("mount probed %d times in total, want 2 after the first probe returned", n)
	}
}
