package agent

import (
	"context"
	"encoding/json"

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

type HostHandlers struct{}

func NewHostHandlers() *HostHandlers { return &HostHandlers{} }

// Overview implements host.overview: a read-only snapshot of the host's OS,
// uptime, memory and local disks.
func (h *HostHandlers) Overview(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	result, rpcErr := collectHostOverview()
	if rpcErr != nil {
		return nil, rpcErr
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
