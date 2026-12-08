//go:build linux

package agent

import (
	"os"
	"syscall"
)

// collectHost fills the platform values from /proc and statfs. A source that
// cannot be read or parsed leaves its field unset.
func collectHost(res *HostOverviewResult) {
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if seconds, err := parseUptime(string(data)); err == nil {
			res.UptimeSeconds = &seconds
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if load, err := parseLoadAvg(string(data)); err == nil {
			res.LoadAverage = &load
		}
	}
	if data, err := os.ReadFile("/proc/meminfo"); err == nil {
		if mem, err := parseMemInfo(string(data)); err == nil {
			res.Memory = &mem
		}
	}
	if data, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if entries, err := parseMountInfo(string(data)); err == nil {
			res.Filesystems, res.FilesystemsIncomplete = collectFilesystems(entries, statfsLinux)
		}
	}
}

func statfsLinux(mountPoint string) (fsStat, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(mountPoint, &st); err != nil {
		return fsStat{}, err
	}
	// Block counts are in units of Frsize; Bsize differs on some FUSE and
	// network filesystems, and very old kernels report no Frsize.
	blockSize := uint64(st.Frsize)
	if blockSize == 0 {
		blockSize = uint64(st.Bsize)
	}
	return fsStat{Total: uint64(st.Blocks) * blockSize, Free: uint64(st.Bavail) * blockSize}, nil
}
