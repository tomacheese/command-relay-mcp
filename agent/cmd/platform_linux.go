//go:build linux

package main

import (
	"fmt"
	"os"
)

// platformMain handles the systemd user-unit subcommands. It reports whether
// it took over; false means run the Agent in the foreground.
func platformMain(args []string) bool {
	if len(args) < 2 {
		return false
	}
	commands := map[string]func([]string) error{
		"install":   runInstall,
		"uninstall": runUninstall,
		"start":     runStart,
		"stop":      runStop,
		"status":    runStatus,
	}
	command, ok := commands[args[1]]
	if !ok {
		return false
	}
	if err := command(args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "command-relay-agent: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
	return true
}

// selfUpdateBlocker returns "" because self-update re-execs in place on Linux.
func selfUpdateBlocker() string { return "" }
