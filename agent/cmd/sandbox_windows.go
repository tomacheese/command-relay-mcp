package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
)

const grantStateFileName = "sandbox-grants.json"

// ensureProfile is replaced in tests to use a throwaway profile.
var ensureProfile = backend.EnsureAppContainerProfile

// sandboxExecMain reports false: the Windows sandbox has no re-exec stage,
// because the AppContainer token is applied by the kernel at process creation.
func sandboxExecMain(args []string) bool { return false }

// grantStatePath is next to the history database, which lives in the Agent's
// data directory.
func grantStatePath(historyDBPath string) string {
	return filepath.Join(filepath.Dir(historyDBPath), grantStateFileName)
}

// desiredReadRoots returns the directories the sandbox may read: the
// COMMAND_READ_ROOTS entries when set, otherwise every fixed local drive.
func desiredReadRoots(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return backend.FixedDriveRoots()
	}
	roots, err := backend.ParseReadRoots(raw)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		return nil, errors.New("COMMAND_READ_ROOTS has no entries")
	}
	return roots, nil
}

// setupSandbox prepares the AppContainer sandbox for command_read: it
// resolves the read roots, creates the profile, reconciles the read grants
// with the previous run, builds the backend and probes it once. It returns
// (nil, false, reason) with the reason logged when command_read cannot be
// offered; there is no unsandboxed fallback.
func setupSandbox(ctx context.Context, cfg agent.Config) (*agent.Manager, bool, string) {
	roots, err := desiredReadRoots(cfg.CommandReadRoots)
	if err != nil {
		log.Printf("agent: command_read disabled: %v", err)
		return nil, false, fmt.Sprintf("invalid read roots: %v", err)
	}
	profile, err := ensureProfile(backend.AppContainerProfileName)
	if err != nil {
		log.Printf("agent: command_read disabled: AppContainer profile: %v", err)
		return nil, false, fmt.Sprintf("AppContainer profile setup failed: %v", err)
	}
	log.Printf("agent: sandbox AppContainer SID %s", profile.SID)

	statePath := grantStatePath(envOr("HISTORY_DB_PATH", "agent-history.db"))
	recorded := reconcileReadGrants(profile.SID, statePath, roots)
	if err := backend.SaveGrantState(statePath, recorded); err != nil {
		log.Printf("agent: ERROR cannot record sandbox read grants in %s (uninstall revokes the fixed drive roots, but cannot revoke COMMAND_READ_ROOTS entries it does not know about): %v", statePath, err)
	}

	sandboxBackend := backend.NewAppContainerBackend(cfg.DefaultShell, profile)
	if ok, detail := agent.ProbeSandbox(sandboxBackend); !ok {
		log.Printf("agent: command_read disabled: the sandbox probe command did not run to exit 0 inside the AppContainer in time (it failed, or timed out; for example, a LocalSystem service cannot start PowerShell there, or PowerShell 7.4 cannot load its core modules when COMMAND_READ_ROOTS leaves the drive root unreadable): %s", detail)
		return nil, false, "AppContainer sandbox probe failed: " + detail
	}
	mgr := agent.NewManager(sandboxBackend, cfg.StdoutBufferBytes, cfg.StderrBufferBytes, cfg.FinishedProcessTTL)
	mgr.StartGC(ctx, time.Minute)
	log.Print("agent: command_read sandbox (AppContainer) ready")
	return mgr, true, ""
}

// reconcileReadGrants revokes roots granted by an earlier run that are no
// longer wanted, grants every wanted root, and returns the roots to record:
// every wanted root (a failed grant may still have left part of the tree
// granted, so a later narrowing must be able to revoke it) plus every stale
// root whose revoke failed, so a later run retries it. A failed grant leaves
// that root unreadable, which is the safe direction; a failed revoke leaves
// the removed root readable until a later run succeeds, so it is logged at
// error level.
func reconcileReadGrants(sid *windows.SID, statePath string, roots []string) []string {
	previous, err := backend.LoadGrantState(statePath)
	if err != nil {
		log.Printf("agent: ignoring sandbox grant state: %v", err)
	}
	var recorded []string
	for _, root := range backend.StaleGrants(previous, roots) {
		if _, statErr := os.Stat(root); errors.Is(statErr, os.ErrNotExist) {
			log.Printf("agent: dropping sandbox read grant record for %s: the directory no longer exists", root)
			continue
		}
		if err := backend.RevokePathAccess(root, sid); err != nil {
			log.Printf("agent: ERROR cannot revoke sandbox read access on %s (it stays readable until a later start succeeds): %v", root, err)
			recorded = append(recorded, root)
			continue
		}
		log.Printf("agent: revoked sandbox read access on %s", root)
	}
	for _, root := range roots {
		recorded = append(recorded, root)
		start := time.Now()
		if err := backend.GrantPathAccess(root, sid, backend.ReadAccessMask, true); err != nil {
			log.Printf("agent: ERROR cannot grant sandbox read access on %s: %v", root, err)
			continue
		}
		log.Printf("agent: sandbox read access granted on %s (%s)", root, time.Since(start).Round(time.Millisecond))
	}
	return recorded
}

// revokeSandboxGrants undoes everything setupSandbox granted: the recorded
// roots plus every fixed drive root, then the profile of the current account.
// It reports every failure but always attempts all steps.
func revokeSandboxGrants(profileName, statePath string) error {
	sid, err := backend.DeriveAppContainerSID(profileName)
	if err != nil {
		return fmt.Errorf("sandbox SID: %w", err)
	}
	var recorded []string
	if statePath != "" {
		if recorded, err = backend.LoadGrantState(statePath); err != nil {
			log.Printf("agent: ignoring sandbox grant state: %v", err)
		}
	}
	drives, driveErr := backend.FixedDriveRoots()
	var errs []error
	if driveErr != nil {
		errs = append(errs, driveErr)
	}
	for _, root := range append(recorded, drives...) {
		if err := backend.RevokePathAccess(root, sid); err != nil {
			errs = append(errs, err)
		}
	}
	if err := backend.DeleteAppContainerProfile(profileName); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
