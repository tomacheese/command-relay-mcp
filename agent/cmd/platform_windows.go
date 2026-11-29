package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/svc"

	"command-relay-mcp/internal/winsvc"
)

// platformMain handles the Windows service subcommands and, when started by
// the Service Control Manager, runs the Agent as a service. It reports
// whether it took over; false means run in the foreground as on Linux.
func platformMain(args []string) bool {
	if len(args) >= 2 {
		commands := map[string]func() error{
			"uninstall": runUninstall,
			"start":     runStart,
			"stop":      runStop,
			"status":    runStatus,
		}
		switch sub := args[1]; sub {
		case "install":
			exitWith(runInstall(args[2:]))
		case "run":
			return false
		default:
			if command, ok := commands[sub]; ok {
				exitWith(command())
			}
		}
	}

	isService, err := svc.IsWindowsService()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: cannot tell whether it runs as a service: %v\n", winsvc.Name, err)
		os.Exit(1)
	}
	if !isService {
		return false
	}
	if err := runService(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", winsvc.Name, err)
		os.Exit(1)
	}
	return true
}

func exitWith(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", winsvc.Name, err)
		os.Exit(1)
	}
	os.Exit(0)
}
