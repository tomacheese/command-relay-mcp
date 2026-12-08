package agent

import (
	"sort"
	"sync"
	"time"
)

// hostFSTimeout bounds the whole filesystem step; it is a variable only so
// tests can lower it.
var hostFSTimeout = 5 * time.Second

// fsStat is the capacity of one mount. FSType overrides the mount table's
// type when the probe learns it itself.
type fsStat struct {
	Total  uint64
	Free   uint64
	FSType string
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
func collectFilesystems(entries []mountEntry, stat fsStatFunc) (filesystems []HostFilesystem, incomplete bool) {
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

	timer := time.NewTimer(hostFSTimeout)
	defer timer.Stop()
collect:
	for i := 0; i < started; i++ {
		select {
		case r := <-results:
			if r.err != nil || r.stat.Total == 0 {
				continue
			}
			fsType := r.entry.FSType
			if r.stat.FSType != "" {
				fsType = r.stat.FSType
			}
			filesystems = append(filesystems, HostFilesystem{MountPoint: r.entry.MountPoint, FSType: fsType, TotalBytes: r.stat.Total, FreeBytes: r.stat.Free})
		case <-timer.C:
			incomplete = true
			break collect
		}
	}
	sort.Slice(filesystems, func(i, j int) bool { return filesystems[i].MountPoint < filesystems[j].MountPoint })
	return filesystems, incomplete
}
