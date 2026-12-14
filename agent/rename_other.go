//go:build !windows

package agent

func isTransientRenameError(error) bool { return false }
