//go:build !windows

package agent

func defaultShellSpec() string { return "/bin/bash -lc" }
