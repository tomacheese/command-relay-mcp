package selfupdate

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	"command-relay-mcp/internal/version"
	"command-relay-mcp/internal/winsvc"
)

// scmService adapts one installed Windows service to serviceController.
type scmService struct {
	service *mgr.Service
}

func (s scmService) Stop(timeout time.Duration) error  { return winsvc.Stop(s.service, timeout) }
func (s scmService) Start(timeout time.Duration) error { return winsvc.Start(s.service, timeout) }

// RunApplyUpdate is the hidden --apply-update mode: the freshly downloaded
// binary stops the service, replaces the installed binary with itself, starts
// the service and rolls back if the service does not reach RUNNING. It
// returns the process exit code. The log goes to <target>.update.log because
// the stopped Agent's own log file is not an appropriate place for it.
func RunApplyUpdate(args []string) int {
	flags := flag.NewFlagSet("apply-update", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	serviceName := flags.String("service-name", winsvc.Name, "")
	target := flags.String("target", "", "")
	staged := flags.String("staged", "", "")
	if err := flags.Parse(args); err != nil || *target == "" || *staged == "" {
		fmt.Fprintf(os.Stderr, "usage: --apply-update --target <installed exe> --staged <new exe> [--service-name <name>]: %v\n", err)
		return 2
	}

	if logFile, err := os.OpenFile(*target+".update.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		defer logFile.Close()
		log.SetOutput(logFile)
	}

	service, closeSCM, err := openService(*serviceName)
	if err != nil {
		log.Printf("update: %v", err)
		return 1
	}
	defer closeSCM()

	log.Printf("update: replacing %s with %s", *target, *staged)
	// This process is the new binary, so its own version is the one that failed.
	recordFailure := func() {
		if err := markFailedVersion(*target, version.Version); err != nil {
			log.Printf("update: cannot record the failed version, the previous version may retry it: %v", err)
		}
	}
	if err := swapBinaries(scmService{service}, *target, *staged, recordFailure); err != nil {
		log.Printf("update: failed: %v", err)
		return 1
	}
	clearFailedVersion(*target)
	log.Printf("update: done, service %s is running the new version", *serviceName)
	return 0
}

func openService(name string) (*mgr.Service, func(), error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the service control manager (the account needs the right to control the service): %w", err)
	}
	s, err := m.OpenService(name)
	if err != nil {
		m.Disconnect()
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil, nil, fmt.Errorf("service %s is not installed", name)
		}
		return nil, nil, fmt.Errorf("open service %s: %w", name, err)
	}
	return s, func() { s.Close(); m.Disconnect() }, nil
}
