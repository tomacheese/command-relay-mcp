package agent

import (
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/windows"
)

// runReadQueryProcess runs cmd inside a Job Object and terminates the whole
// job on cancellation, so a helper the utility spawned cannot outlive the
// query timeout. The job has no kill-on-close flag: a command that finished
// on its own leaves its descendants alone, as on Linux.
func runReadQueryProcess(cmd *exec.Cmd) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create job object: %w", err)
	}
	defer windows.CloseHandle(job)

	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return windows.TerminateJobObject(job, 1)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := assignReadQueryJob(job, cmd.Process.Pid); err != nil {
		// A query must never run outside its job.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("assign process %d to job object: %w", cmd.Process.Pid, err)
	}
	return cmd.Wait()
}

func assignReadQueryJob(job windows.Handle, pid int) error {
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)
	return windows.AssignProcessToJobObject(job, proc)
}
