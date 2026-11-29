package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
)

func sandboxTestConfig(roots string) agent.Config {
	shell := "powershell"
	if override := os.Getenv("RC_TEST_SHELL"); override != "" {
		shell = override
	}
	return agent.Config{
		DefaultShell:       []string{shell},
		StdoutBufferBytes:  4 << 20,
		StderrBufferBytes:  4 << 20,
		FinishedProcessTTL: time.Hour,
		CommandReadRoots:   roots,
	}
}

// useTestProfile makes setupSandbox use a throwaway profile and a history
// database in a temporary directory, and returns the profile name and the
// grant state file path.
func useTestProfile(t *testing.T) (name, statePath string) {
	t.Helper()
	name = fmt.Sprintf("command-relay-cmdtest-%d", os.Getpid())
	dataDir := t.TempDir()
	t.Setenv("HISTORY_DB_PATH", filepath.Join(dataDir, "history.db"))
	original := ensureProfile
	ensureProfile = func(string) (*backend.AppContainerProfile, error) { return backend.EnsureAppContainerProfile(name) }
	t.Cleanup(func() {
		ensureProfile = original
		if err := backend.DeleteAppContainerProfile(name); err != nil {
			t.Errorf("DeleteAppContainerProfile: %v", err)
		}
	})
	return name, filepath.Join(dataDir, grantStateFileName)
}

func hasACEFor(t *testing.T, dir string, sid *windows.SID) bool {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%q): %v", dir, err)
	}
	return strings.Contains(sd.String(), sid.String())
}

func TestSetupSandbox_InvalidReadRootsDisableCommandRead(t *testing.T) {
	useTestProfile(t)
	for _, raw := range []string{`relative\dir`, filepath.Join(t.TempDir(), "missing"), " ; ;"} {
		mgr, ok, reason := setupSandbox(context.Background(), sandboxTestConfig(raw))
		if mgr != nil || ok || !strings.HasPrefix(reason, "invalid read roots: ") {
			t.Errorf("COMMAND_READ_ROOTS=%q: got (%v, %v, %q), want (nil, false, an \"invalid read roots: \" reason)", raw, mgr, ok, reason)
		}
	}
}

func TestSetupSandbox_ProfileFailureDisablesCommandRead(t *testing.T) {
	_, statePath := useTestProfile(t)
	ensureProfile = func(string) (*backend.AppContainerProfile, error) { return nil, errors.New("forced profile failure") }

	mgr, ok, reason := setupSandbox(context.Background(), sandboxTestConfig(t.TempDir()))
	if mgr != nil || ok || reason != "AppContainer profile setup failed: forced profile failure" {
		t.Fatalf("got (%v, %v, %q), want (nil, false, the profile failure reason)", mgr, ok, reason)
	}
	if _, err := os.Stat(statePath); !os.IsNotExist(err) {
		t.Fatalf("grant state was written despite the profile failure: stat err = %v", err)
	}
}

func TestSetupSandbox_GrantsReconcilesAndUninstallRevokes(t *testing.T) {
	name, statePath := useTestProfile(t)
	rootA, rootB := t.TempDir(), t.TempDir()

	mgr, ok, reason := setupSandbox(context.Background(), sandboxTestConfig(rootA))
	if mgr == nil || !ok || reason != "" {
		t.Fatalf("setupSandbox returned (%v, %v, %q), want a working sandbox", mgr, ok, reason)
	}
	sid, err := backend.DeriveAppContainerSID(name)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, _ := backend.LoadGrantState(statePath); !reflect.DeepEqual(recorded, []string{rootA}) {
		t.Fatalf("recorded roots = %v, want [%s]", recorded, rootA)
	}
	if !hasACEFor(t, rootA, sid) {
		t.Fatalf("no read ACE for %s on %s", sid, rootA)
	}

	if mgr, ok, reason := setupSandbox(context.Background(), sandboxTestConfig(rootB)); mgr == nil || !ok || reason != "" {
		t.Fatalf("second setupSandbox returned (%v, %v, %q)", mgr, ok, reason)
	}
	if recorded, _ := backend.LoadGrantState(statePath); !reflect.DeepEqual(recorded, []string{rootB}) {
		t.Fatalf("recorded roots after narrowing = %v, want [%s]", recorded, rootB)
	}
	if hasACEFor(t, rootA, sid) {
		t.Fatalf("read ACE on %s was not revoked after it left COMMAND_READ_ROOTS", rootA)
	}
	if !hasACEFor(t, rootB, sid) {
		t.Fatalf("no read ACE for %s on %s", sid, rootB)
	}

	if err := revokeSandboxGrants(name, statePath); err != nil {
		t.Fatalf("revokeSandboxGrants: %v", err)
	}
	if hasACEFor(t, rootB, sid) {
		t.Fatalf("read ACE on %s survived uninstall", rootB)
	}
}
