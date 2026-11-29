package main

import (
	"context"
	"log"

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

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runAgent(ctx, cfg) }()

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
					log.Printf("agent: %v", err)
					return true, 1
				}
				return false, 0
			}
		case err := <-done:
			if err != nil {
				log.Printf("agent: %v", err)
			} else {
				log.Print("agent: stopped without a stop request")
			}
			return true, 1
		}
	}
}

func runService() error {
	return svc.Run(winsvc.Name, agentService{})
}
