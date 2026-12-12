//go:build !windows

package agent

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// runReadQueryProcess runs cmd in its own process group and kills the whole
// group on cancellation, so a helper the utility spawned cannot outlive the
// query timeout.
func runReadQueryProcess(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cmd.Run()
}
