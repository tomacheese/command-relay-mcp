// Command agent is the Agent entry point. It lives in its own
// subdirectory for the same reason as the Gateway's cmd package.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/selfupdate"
	"command-relay-mcp/internal/version"
)

// versionRequested reports whether args (os.Args) asked for --version.
// Checked before the --landlock-exec branch so the two never collide.
func versionRequested(args []string) bool {
	return len(args) >= 2 && args[1] == "--version"
}

func main() {
	if versionRequested(os.Args) {
		fmt.Println(version.Version)
		return
	}

	// Hidden self-re-exec target for command.read's sandbox. This must
	// be the ONLY code path in this binary that ever calls the Landlock
	// API: Landlock restrictions apply to the calling process for the
	// rest of its life and cannot be lifted, so applying them in a
	// short-lived child that immediately execs the real command keeps the
	// long-running Agent itself unsandboxed for every other command.exec
	// call (see sandbox_linux.go).
	if sandboxExecMain(os.Args) {
		return
	}

	if platformMain(os.Args) {
		return
	}

	cfg := agent.LoadConfig()
	closeLog := redirectLog(cfg)
	defer closeLog()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := runAgent(ctx, cfg); err != nil {
		log.Printf("agent: %v", err)
		closeLog()
		os.Exit(1)
	}
}

// redirectLog sends the standard logger to cfg.LogFilePath. A log file that
// cannot be opened is reported on stderr and logging continues there.
func redirectLog(cfg agent.Config) func() {
	closer, err := agent.OpenLogFile(cfg.LogFilePath)
	if err != nil {
		log.Printf("agent: cannot open log file %q, logging to stderr: %v", cfg.LogFilePath, err)
		return func() {}
	}
	return func() { closer.Close() }
}

// cmdShellWarning returns a startup warning when a Windows Agent is
// configured with cmd.exe, whose output is not forced to UTF-8 and can be
// garbled even after chcp 65001. It returns "" otherwise.
func cmdShellWarning(goos string, shell []string) string {
	if goos != "windows" || len(shell) == 0 || !backend.IsCmdShell(shell[0]) {
		return ""
	}
	return "agent: DEFAULT_SHELL is cmd.exe, which is not supported: non-ASCII output (for example Japanese) can be garbled even after chcp 65001. Use PowerShell (pwsh or powershell) instead"
}

// runAgent connects to every configured Gateway and serves requests until ctx is
// canceled, then terminates every managed process tree. It returns nil for
// a stop requested through ctx.
func runAgent(ctx context.Context, cfg agent.Config) error {
	for _, required := range []struct{ key, value string }{
		{"DEVICE_ID", cfg.DeviceID}, {"DEVICE_SECRET", cfg.DeviceSecret}, {"GATEWAY_URL", cfg.GatewayURL},
	} {
		if required.value == "" {
			return fmt.Errorf("required env var %s not set", required.key)
		}
	}

	if w := cmdShellWarning(runtime.GOOS, cfg.DefaultShell); w != "" {
		log.Print(w)
	}

	hist, err := agent.OpenHistoryStore(envOr("HISTORY_DB_PATH", "agent-history.db"))
	if err != nil {
		return fmt.Errorf("open history store: %w", err)
	}
	defer hist.Close()

	mgr := agent.NewManager(backend.NewDefaultBackend(cfg.DefaultShell), cfg.StdoutBufferBytes, cfg.StderrBufferBytes, cfg.FinishedProcessTTL)

	mgr.StartGC(ctx, time.Minute)
	autoUpdate := cfg.AutoUpdateEnabled
	blocker := selfUpdateBlocker()
	if autoUpdate && blocker != "" {
		autoUpdate = false
	}
	updater := selfupdate.Start(ctx, selfupdate.Options{
		Enabled:        autoUpdate,
		Interval:       cfg.AutoUpdateInterval,
		CurrentVersion: cfg.AgentVersion,
		ReleasesAPIURL: cfg.AutoUpdateReleasesURL,
		DisabledReason: blocker,
	})

	sandboxMgr, sandboxSupported, sandboxReason, err := setupSandboxOrStop(ctx, setupSandbox, cfg)
	if err != nil {
		log.Print("agent: stop requested during sandbox setup")
		mgr.TerminateAll(5000)
		return nil
	}

	hist.StartGC(ctx, cfg.HistoryRetention, time.Hour, func(processID string) bool {
		return agent.ProcessExists(mgr, sandboxMgr, processID)
	})

	cmdHandlers := agent.NewCommandHandlers(mgr, sandboxMgr, hist, cfg.DeviceID, 30_000)
	procHandlers := agent.NewProcessHandlers(mgr, sandboxMgr, hist, cfg.DeviceID)
	execHandlers := agent.NewExecutionHandlers(mgr, sandboxMgr, hist)
	fileHandlers := agent.NewFileHandlers()
	readQueryHandlers := agent.NewReadQueryHandlers()
	tmuxHandlers := agent.NewTmuxHandlers()
	updateHandlers := agent.NewUpdateHandlers(updater)
	hostProcessHandlers := agent.NewHostProcessHandlers()
	hostHandlers := agent.NewHostHandlers(func() (docker, tmux *bool) {
		return detectDockerTmux(runtime.GOOS, exec.LookPath)
	})

	networkHandlers := agent.NewNetworkHandlers()

	d := agent.NewDispatcher()
	d.Handle(proto.MethodExecutionList, execHandlers.List)
	d.Handle(proto.MethodExecutionGet, execHandlers.Get)
	d.Handle(proto.MethodCommandExec, cmdHandlers.Exec)
	d.Handle(proto.MethodCommandRead, cmdHandlers.Read)
	d.Handle(proto.MethodReadQuery, readQueryHandlers.Query)
	d.Handle(proto.MethodTmuxSend, tmuxHandlers.Send)
	d.Handle(proto.MethodTmuxNewSession, tmuxHandlers.NewSession)
	d.Handle(proto.MethodTmuxKillSession, tmuxHandlers.KillSession)
	d.Handle(proto.MethodProcessStart, procHandlers.Start)
	d.Handle(proto.MethodProcessRead, procHandlers.Read)
	d.Handle(proto.MethodProcessWrite, procHandlers.Write)
	d.Handle(proto.MethodProcessWait, procHandlers.Wait)
	d.Handle(proto.MethodProcessTerminate, procHandlers.Terminate)
	d.Handle(proto.MethodProcessList, procHandlers.List)
	d.Handle(proto.MethodHostProcesses, hostProcessHandlers.List)
	d.Handle(proto.MethodDevicePing, agent.Ping)
	d.Handle(proto.MethodUpdateCheck, updateHandlers.Check)
	d.Handle(proto.MethodHostOverview, hostHandlers.Overview)
	d.Handle(proto.MethodProcessSnapshot, hostHandlers.ProcessSnapshot)
	d.Handle(proto.MethodScreenCapture, hostHandlers.ScreenCapture)
	d.Handle(proto.MethodWindowList, hostHandlers.WindowList)
	d.Handle(proto.MethodWindowFocus, hostHandlers.WindowFocus)
	d.Handle(proto.MethodKeyboardSend, hostHandlers.KeyboardSend)
	d.Handle(proto.MethodMouseClick, hostHandlers.MouseClick)
	d.Handle(proto.MethodNetworkDNSLookup, networkHandlers.DNSLookup)
	d.Handle(proto.MethodNetworkTCPProbe, networkHandlers.TCPProbe)
	d.Handle(proto.MethodNetworkHTTPProbe, networkHandlers.HTTPProbe)
	d.Handle(proto.MethodNetworkListeningPorts, networkHandlers.ListeningPorts)
	d.Handle(proto.MethodFileRead, fileHandlers.Read)
	d.Handle(proto.MethodFileStat, fileHandlers.Stat)
	d.Handle(proto.MethodFileList, fileHandlers.List)
	d.Handle(proto.MethodFileWrite, fileHandlers.Write)
	d.Handle(proto.MethodFileUpload, fileHandlers.Upload)
	d.Handle(proto.MethodArchiveUpload, fileHandlers.ArchiveUpload)
	d.Handle(proto.MethodFileDownload, fileHandlers.Download)
	d.Handle(proto.MethodDirectoryDownload, fileHandlers.DirectoryDownload)
	d.Handle(proto.MethodFileMove, fileHandlers.Move)
	d.Handle(proto.MethodFileDelete, fileHandlers.Delete)
	d.Handle(proto.MethodDirectoryCreate, fileHandlers.CreateDirectory)
	d.Handle(proto.MethodFileSearch, fileHandlers.Search)
	d.Handle(proto.MethodContentGrep, fileHandlers.Grep)

	caps := buildCapabilities(runtime.GOOS, sandboxSupported, sandboxReason, updater.DisabledReason(), exec.LookPath)
	// The first measurement completes before the first hello so the Gateway
	// has values from the start.
	prober := agent.NewProber(agent.CollectProbes)
	prober.Measure(ctx)
	go prober.Run(ctx)
	runErr := runConnections(ctx, cfg.Gateways(), d, caps, updater, prober)

	// A graceful stop terminates every process tree this Agent started, not
	// just the Agent itself. On Linux the systemd unit's
	// KillMode=control-group (deploy/systemd/command-relay-agent.service)
	// and on Windows the per-process Job Objects cover the crash case this
	// code can't catch.
	log.Print("agent: shutting down, terminating managed process trees")
	mgr.TerminateAll(5000)
	if sandboxMgr != nil {
		sandboxMgr.TerminateAll(5000)
	}

	if runErr != nil && ctx.Err() == nil {
		return runErr
	}
	return nil
}

// runConnections keeps one Connection per Gateway running over the shared
// Dispatcher and returns once every one of them has stopped, so no handler is
// still running when the caller terminates the managed processes.
func runConnections(ctx context.Context, gateways []agent.Config, d *agent.Dispatcher, caps proto.Capabilities, updates agent.UpdateSource, probes agent.ProbeSource) error {
	updateViews := agent.FanOutUpdates(ctx, updates, len(gateways))
	probeViews := agent.FanOutProbes(ctx, probes, len(gateways))
	errs := make([]error, len(gateways))
	var wg sync.WaitGroup
	for i, gw := range gateways {
		conn := agent.NewConnection(gw, d, caps).WithUpdateSource(updateViews[i]).WithProbeSource(probeViews[i])
		log.Printf("agent: connecting to %s as device %q", gw.RedactedGatewayURL(), gw.DeviceID)
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = conn.Run(ctx)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
