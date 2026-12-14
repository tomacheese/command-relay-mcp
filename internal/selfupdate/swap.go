package selfupdate

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// serviceController is the part of the Service Control Manager the updater
// needs. Start must only succeed once the service reached RUNNING.
type serviceController interface {
	Stop(timeout time.Duration) error
	Start(timeout time.Duration) error
}

const (
	stopTimeout  = 60 * time.Second
	startTimeout = 60 * time.Second
)

// swapBinaries replaces target with staged while the service is stopped and
// starts the service again. If the new binary does not reach RUNNING, the
// previous binary is put back and started instead (not started when the
// failed version's service could not be stopped). Until the service has
// been stopped nothing is changed, so a failed stop leaves the running Agent
// untouched.
//
// The updater itself runs from the staged file, which is renamed to target
// during the swap. Windows allows renaming a running image but not
// overwriting or deleting it, so a failed target is renamed aside to
// target+".failed" instead of being removed.
//
// onRollback runs after the previous binary is back in place and before the
// service is started again, so the restarted version already sees the
// record of the failed update when it checks for releases.
func swapBinaries(service serviceController, target, staged string, onRollback func()) error {
	old, failed := target+".old", target+".failed"
	_ = os.Remove(old)
	_ = os.Remove(failed)

	if err := service.Stop(stopTimeout); err != nil {
		return fmt.Errorf("stop the service (nothing was changed): %w", err)
	}

	if err := os.Rename(target, old); err != nil {
		return errors.Join(fmt.Errorf("move the current binary aside: %w", err), restart(service))
	}
	if err := os.Rename(staged, target); err != nil {
		rollbackErr := os.Rename(old, target)
		return errors.Join(fmt.Errorf("move the new binary into place: %w", err), rollbackErr, restart(service))
	}

	startErr := service.Start(startTimeout)
	if startErr == nil {
		return nil
	}

	// Roll back: the new binary may be running or crash-looping, so stop it
	// first. A stop failure does not prevent restoring the previous binary,
	// but the service is then not started: it is still running (or starting)
	// and a start could only fail with "already running".
	stopErr := service.Stop(stopTimeout)
	renameErr := os.Rename(target, failed)
	restoreErr := os.Rename(old, target)
	var restartErr, notRestartedErr error
	if restoreErr == nil {
		onRollback()
		if stopErr == nil {
			restartErr = service.Start(startTimeout)
		} else {
			notRestartedErr = errors.New("the service was not restarted because it could not be stopped")
		}
	}
	return errors.Join(
		fmt.Errorf("the new version did not reach RUNNING, rolled back to the previous binary: %w", startErr),
		stopErr, renameErr, restoreErr, restartErr, notRestartedErr,
	)
}

func restart(service serviceController) error {
	if err := service.Start(startTimeout); err != nil {
		return fmt.Errorf("restart the service: %w", err)
	}
	return nil
}
