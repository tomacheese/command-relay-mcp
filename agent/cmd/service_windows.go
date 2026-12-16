package main

import (
	"context"
	"log"
	"os"

	"golang.org/x/sys/windows/svc"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/winsvc"
)

// serviceStopWaitHintMs matches TimeoutStopSec=30 of the systemd unit.
const serviceStopWaitHintMs = 30_000

// agentService hosts the Agent under the Service Control Manager.
type agentService struct{}

// Execute runs the Agent until the SCM asks it to stop. A non-zero service
// exit code makes the SCM apply the failure recovery actions (restart after
// 5 seconds), the counterpart of systemd's Restart=on-failure.
func (agentService) Execute(args []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	cfg := agent.LoadConfig()
	closeLog := redirectLog(cfg)
	defer closeLog()
	return runUntilStopped("agent", func(ctx context.Context) error { return runAgent(ctx, cfg) }, requests, changes)
}

// runUntilStopped runs run in the background and answers the SCM until it asks
// the service to stop or run ends on its own, which counts as a failure.
func runUntilStopped(label string, run func(context.Context) error, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()

	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				changes <- request.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending, WaitHint: serviceStopWaitHintMs}
				cancel()
				if err := <-done; err != nil {
					log.Printf("%s: %v", label, err)
					return true, 1
				}
				return false, 0
			}
		case err := <-done:
			if err != nil {
				log.Printf("%s: %v", label, err)
			} else {
				log.Printf("%s: stopped without a stop request", label)
			}
			return true, 1
		}
	}
}

func runService() error {
	return svc.Run(winsvc.Name, agentService{})
}

// elevatedInputService hosts the optional elevated input component.
type elevatedInputService struct{}

func (elevatedInputService) Execute(args []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	closer, err := agent.OpenLogFile(os.Getenv("LOG_FILE_PATH"))
	if err != nil {
		log.Printf("elevated-input: cannot open log file %q, logging to stderr: %v", os.Getenv("LOG_FILE_PATH"), err)
	} else {
		defer closer.Close()
	}
	return runUntilStopped("elevated-input", agent.RunElevatedInputService, requests, changes)
}

func runElevatedInputService() error {
	return svc.Run(winsvc.ElevatedInputName, elevatedInputService{})
}
