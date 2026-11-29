package selfupdate

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/winsvc"
)

// installUpdate stages the new binary next to the running one and starts it
// as a detached updater. A running executable cannot be overwritten on
// Windows and there is no exec-style replacement, so the updater, which is
// the new binary itself, stops the service, swaps the files and starts the
// service again (see RunApplyUpdate).
func installUpdate(destPath string, bin []byte) error {
	staged := destPath + ".new"
	if err := os.WriteFile(staged, bin, 0o755); err != nil {
		return fmt.Errorf("selfupdate: stage the new binary: %w", err)
	}

	updater := exec.Command(staged, "--apply-update", "--service-name", winsvc.Name, "--target", destPath, "--staged", staged)
	updater.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	if err := updater.Start(); err != nil {
		_ = os.Remove(staged)
		return fmt.Errorf("selfupdate: start the updater: %w", err)
	}
	return updater.Process.Release()
}
