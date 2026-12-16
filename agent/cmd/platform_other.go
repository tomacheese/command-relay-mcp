//go:build !windows && !linux

package main

// platformMain handles OS-specific subcommands; there are none outside Windows.
func platformMain(args []string) bool { return false }

// selfUpdateBlocker returns "" because self-update re-execs in place outside Windows.
func selfUpdateBlocker() string { return "" }
