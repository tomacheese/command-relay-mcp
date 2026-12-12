//go:build !windows

package agent

func isMissingPathPlatform(error) bool { return false }
