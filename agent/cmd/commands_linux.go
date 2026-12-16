//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"command-relay-mcp/deploy/systemd"
)

const binaryName = "command-relay-agent"

var errUnitNotInstalled = fmt.Errorf("unit %s is not installed", unitName)

// Test seams: the real systemd user manager and loginctl.
var (
	lookPath     = exec.LookPath
	runSystemctl = func(args ...string) (string, error) {
		return runCommand("systemctl", append([]string{"--user"}, args...)...)
	}
	lingerDisabled = func() bool {
		out, err := runCommand("loginctl", "show-user", strconv.Itoa(os.Getuid()), "--property=Linger", "--value")
		return err == nil && out == "no"
	}
)

func runCommand(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// systemctl runs a user-manager command and wraps a failure with its output.
func systemctl(args ...string) error {
	out, err := runSystemctl(args...)
	if err == nil {
		return nil
	}
	msg := fmt.Sprintf("systemctl --user %s: %v: %s", strings.Join(args, " "), err, out)
	if strings.Contains(out, "bus") {
		msg += " (run it from a login session, or set XDG_RUNTIME_DIR so the user manager can be reached)"
	}
	return errors.New(msg)
}

type installedPaths struct{ home, unitDir, unitPath, binDir, binPath string }

func resolvePaths() (installedPaths, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return installedPaths{}, errors.New("cannot determine the home directory")
	}
	p := installedPaths{home: home, unitDir: unitDir(home, os.Getenv("XDG_CONFIG_HOME")), binDir: binDir(home)}
	p.unitPath = filepath.Join(p.unitDir, unitName)
	p.binPath = filepath.Join(p.binDir, binaryName)
	return p, nil
}

// runInstall copies the running binary to ~/.local/bin, writes the user unit
// and starts it.
func runInstall(args []string) error {
	if err := rejectArgs("install", args); err != nil {
		return err
	}
	if _, err := lookPath("systemctl"); err != nil {
		return errors.New("systemctl not found in PATH: the Agent installs as a systemd user unit")
	}
	p, err := resolvePaths()
	if err != nil {
		return err
	}
	if exists(p.unitPath) {
		return fmt.Errorf("unit %s is already installed; run uninstall first", p.unitPath)
	}
	if exists(dropInDir(p.unitDir)) {
		return fmt.Errorf("%s exists and would override the installed unit; run uninstall, delete that directory, then run install", dropInDir(p.unitDir))
	}
	unit, err := renderUnit(systemd.Unit, os.Environ())
	if err != nil {
		return err
	}

	for _, dir := range []string{p.binDir, p.unitDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	if err := installBinary(p.binPath); err != nil {
		return err
	}
	if err := writeFileAtomic(p.unitPath, []byte(unit), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", p.unitPath, err)
	}
	if err := systemctl("daemon-reload"); err != nil {
		return rollbackUnit(p.unitPath, err)
	}
	if err := systemctl("enable", "--now", unitName); err != nil {
		return rollbackUnit(p.unitPath, err)
	}

	fmt.Printf("installed %s running %s\n", p.unitPath, p.binPath)
	fmt.Printf("state directory: %s\n", filepath.Join(p.home, ".local", "state", binaryName))
	if lingerDisabled() {
		fmt.Println("note: lingering is off, so the Agent stops when you log out; enable it with: loginctl enable-linger \"$USER\"")
	}
	return nil
}

// rollbackUnit removes the unit written by a failed install so a retry is
// not blocked by "already installed".
func rollbackUnit(unitPath string, cause error) error {
	if err := os.Remove(unitPath); err != nil {
		cause = errors.Join(cause, fmt.Errorf("remove %s: %w", unitPath, err))
	}
	if err := systemctl("daemon-reload"); err != nil && err.Error() != cause.Error() {
		cause = errors.Join(cause, err)
	}
	return cause
}

// runUninstall stops and disables the unit, tells the Gateway to forget the
// device, and removes the unit file. The binary and the state directory stay
// unless --purge-data is given. The Gateway is told only after the stop,
// because a still-running Agent would reconnect and register the device again.
func runUninstall(args []string) error {
	opts, err := parseUninstallFlags(args)
	if err != nil {
		return err
	}
	p, err := resolvePaths()
	if err != nil {
		return err
	}
	if !exists(p.unitPath) {
		return errUnitNotInstalled
	}
	var settings map[string]string
	if unit, err := os.ReadFile(p.unitPath); err == nil {
		settings = parseUnitEnv(string(unit))
	} else {
		fmt.Fprintf(os.Stderr, "warning: cannot read %s: %v\n", p.unitPath, err)
	}
	if err := systemctl("disable", "--now", unitName); err != nil {
		return err
	}
	deregisterDevice(settings, os.Stdout, os.Stderr)
	if err := os.Remove(p.unitPath); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return fmt.Errorf("%w; run `systemctl --user daemon-reload` yourself", err)
	}
	if exists(dropInDir(p.unitDir)) {
		fmt.Fprintf(os.Stderr, "warning: %s was left in place; it holds operator overrides (possibly DEVICE_SECRET), delete it before running install\n", dropInDir(p.unitDir))
	}
	if !opts.PurgeData {
		fmt.Printf("removed %s; the binary %s and the state directory were left in place\n", p.unitPath, p.binPath)
		return nil
	}
	fmt.Printf("removed %s\n", p.unitPath)
	return purgeData(p, settings)
}

// purgeData deletes the state directory and the installed binary. Only the
// binary file is removed from ~/.local/bin, which other tools share.
func purgeData(p installedPaths, settings map[string]string) error {
	state := stateDir(p.home, os.Getenv("XDG_STATE_HOME"))
	if custom := settings["HISTORY_DB_PATH"]; custom != "" && !strings.HasPrefix(custom, "%S/") && !strings.HasPrefix(custom, state+string(filepath.Separator)) {
		fmt.Printf("note: HISTORY_DB_PATH of the unit is %s, which is outside %s and was not deleted\n", custom, state)
	}
	var errs []error
	if _, err := removeTree(state, ""); err != nil {
		errs = append(errs, err)
	} else {
		fmt.Printf("removed the state directory %s\n", state)
	}
	if err := os.Remove(p.binPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	} else {
		fmt.Printf("removed the binary %s; %s itself was kept\n", p.binPath, p.binDir)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("the unit was removed but --purge-data did not finish: %w", err)
	}
	return nil
}

func runStart(args []string) error { return unitAction("start", args) }
func runStop(args []string) error  { return unitAction("stop", args) }

func unitAction(verb string, args []string) error {
	if err := rejectArgs(verb, args); err != nil {
		return err
	}
	p, err := resolvePaths()
	if err != nil {
		return err
	}
	if !exists(p.unitPath) {
		return errUnitNotInstalled
	}
	if err := systemctl(verb, unitName); err != nil {
		return err
	}
	fmt.Printf("%s: %s done\n", binaryName, verb)
	return nil
}

// runStatus prints the unit's active state. A stopped unit is not an error
// (is-active exits non-zero then); a missing one is.
func runStatus(args []string) error {
	if err := rejectArgs("status", args); err != nil {
		return err
	}
	p, err := resolvePaths()
	if err != nil {
		return err
	}
	if !exists(p.unitPath) {
		return errUnitNotInstalled
	}
	state, _ := runSystemctl("is-active", unitName)
	if state == "" {
		state = "unknown"
	}
	fmt.Printf("%s: %s\n", binaryName, state)
	return nil
}

// installBinary copies the running executable to dest (temp file + rename,
// so a running Agent keeps its old inode), unless it already is dest.
func installBinary(dest string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the running executable: %w", err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(dest); err == nil {
		a, errA := os.Stat(self)
		b, errB := os.Stat(real)
		if errA == nil && errB == nil && os.SameFile(a, b) {
			return nil
		}
	}
	src, err := os.Open(self)
	if err != nil {
		return err
	}
	defer src.Close()
	return writeFileFrom(dest, src, 0o755)
}

func writeFileAtomic(dest string, data []byte, mode os.FileMode) error {
	return writeFileFrom(dest, strings.NewReader(string(data)), mode)
}

func writeFileFrom(dest string, r io.Reader, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".command-relay-agent-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dest)
}
