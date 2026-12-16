package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows/svc"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/selfupdate"
	"command-relay-mcp/internal/winsvc"
)

// platformMain handles the Windows service subcommands and, when started by
// the Service Control Manager, runs the Agent as a service. It reports
// whether it took over; false means run in the foreground as on Linux.
func platformMain(args []string) bool {
	if len(args) >= 2 {
		commands := map[string]func() error{
			"start":  runStart,
			"stop":   runStop,
			"status": runStatus,
		}
		switch sub := args[1]; sub {
		case agent.ScreenHelperArg:
			os.Exit(agent.RunScreenHelper(args[1:]))
		case agent.InputHelperArg:
			os.Exit(agent.RunInputHelper(args[1:]))
		case agent.ScreenResidentArg:
			os.Exit(agent.RunScreenResident(args[1:]))
		case "install":
			exitWith(runInstall(args[2:]))
		case "uninstall":
			exitWith(runUninstall(args[2:]))
		case "install-elevated-input":
			exitWith(runInstallElevatedInput(args[2:]))
		case "uninstall-elevated-input":
			exitWith(runUninstallElevatedInput(args[2:]))
		case agent.ElevatedInputServiceArg:
			exitWith(runElevatedInputService())
		case "run":
			return false
		case "--apply-update":
			os.Exit(selfupdate.RunApplyUpdate(args[2:]))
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

// selfUpdateBlocker explains why self-update cannot work in this run, or
// returns "" when it can. Applying an update stops and restarts the Windows
// service, so a foreground run has nothing to restart it.
func selfUpdateBlocker() string {
	if isService, err := svc.IsWindowsService(); err != nil || !isService {
		return "not running as a Windows service"
	}
	return ""
}

func exitWith(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", winsvc.Name, err)
		os.Exit(1)
	}
	os.Exit(0)
}
