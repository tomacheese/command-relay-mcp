package agent

import (
	"context"
	"encoding/json"
	"os"
	"runtime"

	"command-relay-mcp/internal/proto"
)

// HostLoadAverage is the 1, 5 and 15 minute load average.
type HostLoadAverage struct {
	One     float64 `json:"one"`
	Five    float64 `json:"five"`
	Fifteen float64 `json:"fifteen"`
}

// HostMemory is physical memory in bytes. AvailableBytes is nil when the
// platform reports only the total.
type HostMemory struct {
	TotalBytes     uint64  `json:"total_bytes"`
	AvailableBytes *uint64 `json:"available_bytes,omitempty"`
}

// HostFilesystem is one mounted filesystem. FreeBytes is the space available
// to an unprivileged user, the figure df shows as "Avail".
type HostFilesystem struct {
	MountPoint string `json:"mount_point"`
	FSType     string `json:"fs_type,omitempty"`
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
}

// HostOverviewResult is the result of host.overview. A value the platform
// cannot provide is nil or empty and therefore omitted, never zero-filled.
type HostOverviewResult struct {
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Hostname string `json:"hostname,omitempty"`

	UptimeSeconds *int64           `json:"uptime_seconds,omitempty"`
	LoadAverage   *HostLoadAverage `json:"load_average,omitempty"`
	Memory        *HostMemory      `json:"memory,omitempty"`
	Filesystems   []HostFilesystem `json:"filesystems,omitempty"`
	// FilesystemsIncomplete is true when a mount did not answer in time and
	// is missing from Filesystems.
	FilesystemsIncomplete bool `json:"filesystems_incomplete,omitempty"`

	Docker *bool `json:"docker,omitempty"`
	Tmux   *bool `json:"tmux,omitempty"`
}

// HostAvailability reports whether the docker and tmux executables are
// currently found on PATH (tmux is never reported on Windows).
type HostAvailability func() (docker, tmux *bool)

type HostHandlers struct {
	avail HostAvailability
}

func NewHostHandlers(avail HostAvailability) *HostHandlers {
	return &HostHandlers{avail: avail}
}

// Overview implements host.overview. It only reads OS state and never fails:
// a value that cannot be collected is left out of the result.
func (h *HostHandlers) Overview(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	res := HostOverviewResult{OS: runtime.GOOS, Arch: runtime.GOARCH}
	if name, err := os.Hostname(); err == nil {
		res.Hostname = name
	}
	if h.avail != nil {
		res.Docker, res.Tmux = h.avail()
	}
	collectHost(&res)
	return res, nil
}
