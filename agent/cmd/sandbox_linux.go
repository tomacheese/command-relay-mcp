package main

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
	"github.com/landlock-lsm/go-landlock/landlock"
)

// sandboxExecMain handles the hidden --landlock-exec re-exec target for
// command_read's sandbox. It reports whether args selected that mode; on
// success landlockExecMain never returns because syscall.Exec replaces
// this process.
func sandboxExecMain(args []string) bool {
	if len(args) >= 3 && args[1] == "--landlock-exec" && args[2] == "--" {
		landlockExecMain(args[3:])
		return true
	}
	return false
}

// setupSandbox probes Landlock once and, when available, returns the
// manager that serves command_read. The string is the reason the sandbox is
// unavailable, empty when it is supported.
func setupSandbox(ctx context.Context, cfg agent.Config) (*agent.Manager, bool, string) {
	selfPath, err := os.Executable()
	if err != nil {
		log.Fatalf("agent: os.Executable: %v", err)
	}
	sandboxBackend := backend.NewSandboxedBackend(selfPath, cfg.DefaultShell)
	if ok, detail := agent.ProbeSandbox(sandboxBackend); !ok {
		log.Printf("agent: sandbox (Landlock) probe failed or timed out; command_read will return unsupported: %s", detail)
		return nil, false, "Landlock sandbox probe failed or timed out: " + detail
	}
	mgr := agent.NewManager(sandboxBackend, cfg.StdoutBufferBytes, cfg.StderrBufferBytes, cfg.FinishedProcessTTL)
	mgr.StartGC(ctx, time.Minute)
	return mgr, true, ""
}

// landlockExecMain applies a strict, non-BestEffort Landlock ruleset —
// read-only over the whole filesystem except a private per-invocation
// scratch directory — then execs the real command, replacing this
// process. It never returns on success; on any setup failure it exits
// with backend.SandboxSetupFailedExitCode instead of falling through to
// running the command unsandboxed.
//
// The exit code alone cannot signal "setup failed" to the parent. A
// successful syscall.Exec fully replaces this process image with the
// sandboxed command's, so the parent would otherwise be unable to tell
// that command legitimately exiting 111 apart from this wrapper failing
// setup — a command's own non-zero exit is never a protocol error. A
// status pipe, inherited on the reserved backend.statusPipeFD, carries
// that signal out-of-band instead: marked close-on-exec here, so a
// successful exec closes it automatically (silence = success), while
// every failure path below writes to it before exiting.
func landlockExecMain(execArgv []string) {
	statusFD := os.NewFile(3, "sandbox-status")
	syscall.CloseOnExec(3)
	fail := func() {
		statusFD.Write([]byte{1})
		os.Exit(backend.SandboxSetupFailedExitCode)
	}

	if len(execArgv) == 0 {
		fail()
	}
	// The parent (backend.SandboxedBackend.Start) creates and later removes
	// the scratch directory — this process's own image is gone by the time
	// the command exits (syscall.Exec replaces it), so only the parent can
	// clean it up (the scratch area is "writable, ephemeral").
	scratchDir := os.Getenv("RC_SANDBOX_SCRATCH_DIR")
	if scratchDir == "" {
		fail()
	}
	linkHostHomeEntries(os.Getenv("HOME"), scratchDir)
	os.Setenv("TMPDIR", scratchDir)
	os.Setenv("HOME", scratchDir)

	// Strict mode only: BestEffort() would silently downgrade protection
	// on partial kernel support, which is forbidden for the same reason
	// falling back to command.exec is forbidden. Network denial is
	// already in place by this point —
	// SandboxedBackend joined a fresh network namespace at process
	// creation — so RestrictPaths only needs to cover the filesystem.
	// /dev/null is explicitly writable: it's a no-op sink that changes no
	// persistent state, so denying writes to it (the RODirs("/") default)
	// breaks the common `>/dev/null` redirect for no security benefit.
	if err := landlock.V4.RestrictPaths(landlock.RODirs("/"), landlock.RWDirs(scratchDir), landlock.RWFiles("/dev/null")); err != nil {
		fail()
	}

	path, lookErr := exec.LookPath(execArgv[0])
	if lookErr != nil {
		fail()
	}
	if err := syscall.Exec(path, execArgv, os.Environ()); err != nil {
		fail()
	}
}

// hostHomeEntriesToLink are the login-shell profile scripts and XDG base
// directories symlinked from the real host HOME into the sandbox's
// scratch HOME (see linkHostHomeEntries). This list is deliberately
// generic — shell profile filenames plus the XDG Base Directory
// names — rather than any specific tool manager's own directory, so it
// keeps working for whichever user-level tool manager (mise, asdf, ...)
// the host happens to use.
var hostHomeEntriesToLink = []string{
	".profile", ".bash_profile", ".bash_login", ".bashrc",
	".zshenv", ".zprofile", ".zshrc",
	".config", ".local", ".cache",
}

// linkHostHomeEntries symlinks hostHomeEntriesToLink's existing entries
// from realHome into scratchDir, so a login shell run with HOME=scratchDir
// still sources the host's ~/.profile and resolves the same PATH/XDG
// config a normal command_exec session would — without making scratchDir
// itself an alias for the whole real HOME (issue #31). Landlock is applied
// after this and after HOME is repointed to scratchDir, so it resolves
// these through the symlink to the real, RODirs("/")-covered path: reads
// succeed, writes still don't, and any new top-level entry a command
// creates under $HOME (not one of these names) lands in scratchDir itself,
// which stays writable.
//
// Best-effort: a missing realHome, or an entry that doesn't exist or
// can't be symlinked, is skipped rather than failing sandbox setup — a
// host without a user-level tool manager (or without HOME set at all)
// must see no behavior change.
func linkHostHomeEntries(realHome, scratchDir string) {
	if realHome == "" {
		return
	}
	for _, name := range hostHomeEntriesToLink {
		target := filepath.Join(realHome, name)
		if _, err := os.Lstat(target); err != nil {
			continue
		}
		os.Symlink(target, filepath.Join(scratchDir, name))
	}
}
