package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/backend"
	"command-relay-mcp/internal/winsvc"
)

const (
	serviceDisplayName = "Command Relay Agent"
	serviceDescription = "Connects this machine to a Command Relay Gateway so an MCP client can run commands and manage files here."
	serviceWaitTimeout = 30 * time.Second
	// recoveryResetPeriodSeconds is how long the service must run before the
	// SCM forgets earlier failures.
	recoveryResetPeriodSeconds = 24 * 60 * 60
)

var errServiceNotInstalled = errors.New("service is not installed")

// runInstall copies the executable to its install directory and registers
// the Windows service for the chosen account type.
func runInstall(args []string) error {
	opts, err := parseInstallFlags(args)
	if err != nil {
		return err
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("install requires an elevated (Administrator) prompt")
	}

	account, password := "", "" // LocalSystem
	if opts.Account == accountUser {
		current, err := user.Current()
		if err != nil {
			return fmt.Errorf("look up the current user: %w", err)
		}
		if invoking := invokingUserName(current.Uid, current.Username); opts.User != "" && !strings.EqualFold(opts.User, invoking) {
			return fmt.Errorf("--user must be the invoking user %s, got %s", invoking, opts.User)
		}
		account = current.Username
		if password = os.Getenv(opts.PasswordEnv); password == "" {
			return fmt.Errorf("environment variable %s (--password-env) is empty or not set", opts.PasswordEnv)
		}
	}

	installDir, dataDir, err := installDirs(opts.Account, os.Getenv("ProgramFiles"), os.Getenv("ProgramData"), os.Getenv("LOCALAPPDATA"))
	if err != nil {
		return err
	}
	env, err := serviceEnv(os.Environ(), dataDir)
	if err != nil {
		return err
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service control manager: %w", err)
	}
	defer m.Disconnect()
	if existing, err := m.OpenService(winsvc.Name); err == nil {
		existing.Close()
		return fmt.Errorf("service %s is already installed; run uninstall first", winsvc.Name)
	}

	for _, dir := range []string{installDir, dataDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	exePath, err := installBinary(installDir)
	if err != nil {
		return err
	}
	if account != "" {
		if err := grantServiceLogonRight(account); err != nil {
			return fmt.Errorf("grant the log on as a service right to %s: %w", account, err)
		}
	}

	s, err := m.CreateService(winsvc.Name, exePath, mgr.Config{
		DisplayName:      serviceDisplayName,
		Description:      serviceDescription,
		StartType:        mgr.StartAutomatic,
		ServiceStartName: account,
		Password:         password,
	})
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()
	if err := configureService(s, winsvc.Name, env); err != nil {
		if deleteErr := s.Delete(); deleteErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the half-installed service: %w", deleteErr))
		}
		return err
	}

	if opts.Account == accountUser {
		registerScreenHelper(exePath)
	}

	fmt.Printf("installed service %s (%s) running %s\n", winsvc.Name, accountLabel(account), exePath)
	fmt.Printf("data directory: %s\nstart it with: %s start\n", dataDir, filepath.Base(exePath))
	return nil
}

// registerScreenHelper is best effort: screen_capture is optional, and the
// device's tools.screen_capture capability reports a missing registration.
func registerScreenHelper(exePath string) {
	if err := agent.RegisterScreenHelper(exePath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the screen capture helper was not registered: %v\n", err)
		return
	}
	fmt.Println("registered the screen capture helper for logon (it starts at the next logon)")
}

// removeScreenHelper stops the invoking user's resident helper, which keeps
// the installed image open, and removes its logon registration.
func removeScreenHelper(installedExe string) {
	if installedExe == "" {
		fmt.Fprintln(os.Stderr, "warning: cannot read the installed executable path from the service; a running screen capture helper was not stopped")
	} else if err := agent.StopScreenHelpers(installedExe); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the screen capture helper was not stopped: %v\n", err)
	}
	if err := agent.UnregisterScreenHelper(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the screen capture helper logon registration was not removed: %v\n", err)
	}
}

// installedExecutable reads the service's executable path, or "" when the
// service configuration cannot be read.
func installedExecutable(s *mgr.Service) string {
	config, err := s.Config()
	if err != nil {
		return ""
	}
	args, err := windows.DecomposeCommandLine(config.BinaryPathName)
	if err != nil || len(args) == 0 {
		return ""
	}
	return args[0]
}

func accountLabel(account string) string {
	if account == "" {
		return "LocalSystem"
	}
	return account
}

// configureService stores the environment in the registry key of the service
// called name and sets the SCM failure recovery: restart after 5 seconds, also
// on a non-zero exit code rather than only on a crash.
func configureService(s *mgr.Service, name string, env []string) error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+name, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open the service registry key: %w", err)
	}
	defer key.Close()
	if err := key.SetStringsValue("Environment", env); err != nil {
		return fmt.Errorf("store the service environment: %w", err)
	}

	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, recoveryResetPeriodSeconds); err != nil {
		return fmt.Errorf("set recovery actions: %w", err)
	}
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return fmt.Errorf("enable recovery on non-zero exit codes: %w", err)
	}
	return nil
}

// installBinary copies the running executable into installDir and returns
// the installed path. The install directory is what the service runs, and
// what self-update replaces.
func installBinary(installDir string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the running executable: %w", err)
	}
	dest := filepath.Join(installDir, "command-relay-agent.exe")
	if strings.EqualFold(filepath.Clean(self), filepath.Clean(dest)) {
		return dest, nil
	}
	src, err := os.Open(self)
	if err != nil {
		return "", err
	}
	defer src.Close()
	tmp, err := os.CreateTemp(installDir, ".command-relay-agent-install-*")
	if err != nil {
		return "", fmt.Errorf("create a temporary file in %s: %w", installDir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op once the rename below succeeds
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		return "", fmt.Errorf("copy the executable: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return "", fmt.Errorf("install the executable as %s: %w", dest, err)
	}
	return dest, nil
}

func openInstalledService() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, fmt.Errorf("connect to the service control manager: %w", err)
	}
	s, err := m.OpenService(winsvc.Name)
	if err != nil {
		m.Disconnect()
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil, nil, errServiceNotInstalled
		}
		return nil, nil, fmt.Errorf("open service %s: %w", winsvc.Name, err)
	}
	return m, s, nil
}

func runUninstall() error {
	m, s, err := openInstalledService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := winsvc.Stop(s, serviceWaitTimeout); err != nil {
		return err
	}
	// The service's registry key, and with it its HISTORY_DB_PATH, is gone
	// once the service is deleted.
	statePath := ""
	if historyDB := serviceEnvValue("HISTORY_DB_PATH"); historyDB != "" {
		statePath = grantStatePath(historyDB)
	} else {
		fmt.Fprintln(os.Stderr, "warning: cannot read HISTORY_DB_PATH from the service environment; only the fixed drive roots will be revoked, not COMMAND_READ_ROOTS entries")
	}
	installedExe := installedExecutable(s)
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service %s: %w", winsvc.Name, err)
	}
	fmt.Printf("removed service %s; the install and data directories were left in place\n", winsvc.Name)
	removeScreenHelper(installedExe)
	if err := revokeSandboxGrants(backend.AppContainerProfileName, statePath); err != nil {
		fmt.Fprintf(os.Stderr, "warning: the command_read sandbox grants were not fully removed: %v\n", err)
	}
	return nil
}

// serviceEnvValue returns a value from the service's stored Environment, or
// "" when the key or value is missing.
func serviceEnvValue(name string) string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+winsvc.Name, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	env, _, err := key.GetStringsValue("Environment")
	if err != nil {
		return ""
	}
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func runStart() error {
	m, s, err := openInstalledService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := winsvc.Start(s, serviceWaitTimeout); err != nil {
		return err
	}
	fmt.Printf("service %s is running\n", winsvc.Name)
	return nil
}

func runStop() error {
	m, s, err := openInstalledService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	if err := winsvc.Stop(s, serviceWaitTimeout); err != nil {
		return err
	}
	fmt.Printf("service %s is stopped\n", winsvc.Name)
	return nil
}

// runStatus prints the service state; a missing service is an error so the
// command exits non-zero.
func runStatus() error {
	m, s, err := openInstalledService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return fmt.Errorf("query service %s: %w", winsvc.Name, err)
	}
	fmt.Printf("%s: %s\n", winsvc.Name, winsvc.StateName(status.State))
	return nil
}
