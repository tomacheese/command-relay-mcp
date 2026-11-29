//go:build !windows

package main

// platformMain handles OS-specific subcommands; there are none outside Windows.
func platformMain(args []string) bool { return false }
