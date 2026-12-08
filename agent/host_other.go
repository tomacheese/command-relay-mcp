//go:build !linux && !windows

package agent

// collectHost has no platform-specific values here; only the portable fields
// are reported.
func collectHost(res *HostOverviewResult) {}
