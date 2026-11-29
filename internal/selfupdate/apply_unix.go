//go:build !windows

package selfupdate

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// replaceBinary atomically overwrites destPath with data: it writes a
// temp file in destPath's own directory (so the following rename stays
// on the same filesystem), makes it executable, then renames it over
// destPath. A process already running destPath keeps its old inode open
// and is unaffected until it re-execs.
func replaceBinary(destPath string, data []byte) error {
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".command-relay-agent-update-*")
	if err != nil {
		return fmt.Errorf("selfupdate: create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op once the rename below succeeds

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("selfupdate: write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("selfupdate: close temp file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("selfupdate: chmod temp file: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("selfupdate: rename into place: %w", err)
	}
	return nil
}

// execSelf replaces the current process image with argv0, keeping the
// same PID and cgroup — this is what lets the Agent "restart" after a
// self-update without involving systemd's Restart= policy. It is a
// package variable so tests can observe the call without actually
// exec'ing (a successful syscall.Exec never returns).
var execSelf = func(argv0 string, argv, envv []string) error {
	return syscall.Exec(argv0, argv, envv)
}

// installUpdate replaces the running binary at destPath with bin and
// re-execs into it.
func installUpdate(destPath string, bin []byte) error {
	if err := replaceBinary(destPath, bin); err != nil {
		return err
	}

	// If execSelf fails, destPath now holds the new binary but this
	// process's in-memory CurrentVersion is unchanged, so the next check
	// (Interval from now) will see the same update again and retry — this
	// matches the package's log-and-defer error policy for every other
	// applyUpdate failure; automatic backoff/rollback here is an explicit
	// non-goal.
	if err := execSelf(destPath, os.Args, os.Environ()); err != nil {
		return fmt.Errorf("selfupdate: re-exec %q: %w", destPath, err)
	}
	return nil
}
