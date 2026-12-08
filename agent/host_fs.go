package agent

import (
	"sort"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

// hostFSTimeout bounds the whole filesystem step; it is a variable only so
// tests can lower it.
var hostFSTimeout = 5 * time.Second

// fsStat is the capacity of one mount.
type fsStat struct {
	Total uint64
	Free  uint64
}

type fsStatFunc func(mountPoint string) (fsStat, error)

// hostFSInFlight holds the mount points whose probe has not returned. A
// probe blocked on a dead network mount cannot be cancelled, so a mount in
// this set is not probed again; that keeps repeated calls from piling up one
// stuck goroutine each.
var (
	hostFSMu       sync.Mutex
	hostFSInFlight = map[string]struct{}{}
)

type fsProbeResult struct {
	entry mountEntry
	stat  fsStat
	err   error
}

// collectFilesystems probes every entry concurrently and returns what
// answered within hostFSTimeout, sorted by mount point. incomplete is true
// when a mount was skipped or did not answer in time. A mount whose probe
// fails or reports no capacity is dropped without marking incomplete.
func collectFilesystems(entries []mountEntry, stat fsStatFunc) (disks []proto.HostDisk, incomplete bool) {
	// Buffered so a probe that finishes after the deadline never blocks.
	results := make(chan fsProbeResult, len(entries))
	started := 0
	for _, e := range entries {
		hostFSMu.Lock()
		_, busy := hostFSInFlight[e.MountPoint]
		if !busy {
			hostFSInFlight[e.MountPoint] = struct{}{}
		}
		hostFSMu.Unlock()
		if busy {
			incomplete = true
			continue
		}
		started++
		go func(e mountEntry) {
			s, err := stat(e.MountPoint)
			hostFSMu.Lock()
			delete(hostFSInFlight, e.MountPoint)
			hostFSMu.Unlock()
			results <- fsProbeResult{entry: e, stat: s, err: err}
		}(e)
	}

	answered := 0
	add := func(r fsProbeResult) {
		answered++
		if r.err != nil || r.stat.Total == 0 {
			return
		}
		disks = append(disks, proto.HostDisk{Path: r.entry.MountPoint, FSType: r.entry.FSType, TotalBytes: r.stat.Total, FreeBytes: r.stat.Free})
	}
	timer := time.NewTimer(hostFSTimeout)
	defer timer.Stop()
wait:
	for answered < started {
		select {
		case r := <-results:
			add(r)
		case <-timer.C:
			// A probe that finished at the deadline is already buffered and
			// must not be reported as missing.
			for answered < started {
				select {
				case r := <-results:
					add(r)
				default:
					break wait
				}
			}
		}
	}
	if answered < started {
		incomplete = true
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Path < disks[j].Path })
	return disks, incomplete
}
