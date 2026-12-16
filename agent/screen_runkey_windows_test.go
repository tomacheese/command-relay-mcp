//go:build windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// useTestRunKey points the registration at a throwaway subkey so a test never
// touches the real logon entries.
func useTestRunKey(t *testing.T) {
	t.Helper()
	oldKey, oldValue := screenRunKeyPath, screenRunValue
	path := fmt.Sprintf(`Software\CommandRelayMcpTest\run-%d`, time.Now().UnixNano())
	screenRunKeyPath, screenRunValue = path, "CommandRelayScreenHelperTest"
	t.Cleanup(func() {
		screenRunKeyPath, screenRunValue = oldKey, oldValue
		if err := registry.DeleteKey(registry.CURRENT_USER, path); err != nil && !errors.Is(err, registry.ErrNotExist) {
			t.Errorf("remove the test key: %v", err)
		}
	})
}

func TestRegisterAndUnregisterScreenHelper(t *testing.T) {
	useTestRunKey(t)
	exe := `C:\Program Files\Command Relay\command-relay-agent.exe`

	if _, err := readScreenRunValue(); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("read before registering: error = %v, want not exist", err)
	}
	if err := RegisterScreenHelper(exe); err != nil {
		t.Fatalf("RegisterScreenHelper: %v", err)
	}
	value, err := readScreenRunValue()
	if err != nil {
		t.Fatalf("read after registering: %v", err)
	}
	if want := `"C:\Program Files\Command Relay\command-relay-agent.exe" --screen-capture-resident`; value != want {
		t.Errorf("Run value = %q, want %q", value, want)
	}
	if got, ok := screenRunCommandExe(value); !ok || got != exe {
		t.Errorf("screenRunCommandExe = %q, %v, want %q", got, ok, exe)
	}

	if err := UnregisterScreenHelper(); err != nil {
		t.Fatalf("UnregisterScreenHelper: %v", err)
	}
	if _, err := readScreenRunValue(); !errors.Is(err, registry.ErrNotExist) {
		t.Errorf("read after unregistering: error = %v, want not exist", err)
	}
	if err := UnregisterScreenHelper(); err != nil {
		t.Errorf("a second UnregisterScreenHelper must be a no-op, got %v", err)
	}
}

func TestUnregisterScreenHelperWithoutTheKeyIsANoOp(t *testing.T) {
	useTestRunKey(t)
	if err := UnregisterScreenHelper(); err != nil {
		t.Fatalf("UnregisterScreenHelper: %v", err)
	}
}

func TestScreenCaptureUnavailableReasonFollowsTheRegistration(t *testing.T) {
	if isLocalSystem() {
		t.Skip("running as LocalSystem")
	}
	useTestRunKey(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := RegisterScreenHelper(self); err != nil {
		t.Fatal(err)
	}
	if got := ScreenCaptureUnavailableReason(); got != "" {
		t.Errorf("reason with this executable registered = %q, want none", got)
	}
	if err := RegisterScreenHelper(`C:\somewhere\else\agent.exe`); err != nil {
		t.Fatal(err)
	}
	if got, want := ScreenCaptureUnavailableReason(), "the screen and input helper is not registered: reinstall the service with --account user"; got != want {
		t.Errorf("reason with another executable registered = %q, want %q", got, want)
	}
}

// startSleeper runs a copy of ping.exe from dir, so its image path is unique to
// the test.
func startSleeper(t *testing.T, dir, name string) (*exec.Cmd, string, <-chan struct{}) {
	t.Helper()
	ping, err := exec.LookPath("ping.exe")
	if err != nil {
		t.Skipf("ping.exe is not available: %v", err)
	}
	data, err := os.ReadFile(ping)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, "-n", "60", "127.0.0.1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", path, err)
	}
	// Closed, not sent on, so both the test body and the cleanup can wait.
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-exited
	})
	return cmd, path, exited
}

func TestStopScreenHelpersEndsOnlyProcessesOfThatExecutable(t *testing.T) {
	dir := t.TempDir()
	_, target, targetExited := startSleeper(t, dir, "helper-a.exe")
	other, _, otherExited := startSleeper(t, dir, "helper-b.exe")

	if err := StopScreenHelpers(target); err != nil {
		t.Fatalf("StopScreenHelpers: %v", err)
	}
	select {
	case <-targetExited:
	case <-time.After(10 * time.Second):
		t.Fatal("the process running the target executable was not terminated")
	}
	select {
	case <-otherExited:
		t.Fatal("a process running another executable was terminated")
	case <-time.After(500 * time.Millisecond):
	}
	if other.ProcessState != nil {
		t.Error("the other process has exited")
	}
}

func TestStopScreenHelpersLeavesTheCallerAlone(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Terminating itself would end the test binary before this returns.
	if err := StopScreenHelpers(self); err != nil {
		t.Fatalf("StopScreenHelpers: %v", err)
	}
}
