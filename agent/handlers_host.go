package agent

import (
	"context"
	"encoding/json"
	"os"

	"command-relay-mcp/internal/proto"
)

// x/sys/windows does not define the RtlGetVersion product types or the
// build number where Windows 11 starts.
const (
	verNTWorkstation      = 1
	verNTDomainController = 2
	verNTServer           = 3
	driveFixed            = 3
	windows11FirstBuild   = 22000
	millisecondsPerSecond = 1000
)

// collectHostOverview is a seam so tests can replace the OS-specific
// collector.
var collectHostOverview = platformHostOverview

// HostAvailability reports whether the docker and tmux executables are
// currently found on PATH (tmux is never reported on Windows).
type HostAvailability func() (docker, tmux *bool)

type HostHandlers struct {
	avail HostAvailability
}

// NewHostHandlers returns the host.overview handler. A nil avail leaves the
// docker and tmux fields out of the result.
func NewHostHandlers(avail HostAvailability) *HostHandlers { return &HostHandlers{avail: avail} }

// Overview implements host.overview: a read-only snapshot of the host's OS,
// hostname, uptime, load, memory, local disks and docker/tmux availability.
func (h *HostHandlers) Overview(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	result, rpcErr := collectHostOverview()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if name, err := os.Hostname(); err == nil {
		result.Hostname = name
	}
	if h.avail != nil {
		result.Docker, result.Tmux = h.avail()
	}
	return result, nil
}

// windowsOSName derives the product family from the build number and product
// type, because the registry ProductName still says "Windows 10" on Windows 11
// and a client and a server edition can share a build number.
func windowsOSName(build uint32, productType byte) string {
	switch productType {
	case verNTWorkstation:
		if build >= windows11FirstBuild {
			return "Windows 11"
		}
		return "Windows 10"
	case verNTDomainController, verNTServer:
		return "Windows Server"
	default:
		return "Windows"
	}
}

func isFixedDrive(driveType uint32) bool { return driveType == driveFixed }

func uptimeSeconds(milliseconds uint64) uint64 { return milliseconds / millisecondsPerSecond }
