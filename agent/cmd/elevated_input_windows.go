package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	"command-relay-mcp/agent"
	"command-relay-mcp/internal/winsvc"
)

// runInstallElevatedInput installs the optional LocalSystem component that
// delivers GUI input to windows above medium integrity for the user-account
// Agent. It never changes the Agent service.
func runInstallElevatedInput(args []string) error {
	if err := parseElevatedInputArgs("install-elevated-input", args); err != nil {
		return err
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("install-elevated-input requires an elevated (Administrator) prompt")
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service control manager: %w", err)
	}
	defer m.Disconnect()
	if existing, err := m.OpenService(winsvc.ElevatedInputName); err == nil {
		existing.Close()
		return fmt.Errorf("service %s is already installed; run uninstall-elevated-input first", winsvc.ElevatedInputName)
	}

	account, agentExe, err := installedAgentAccount(m)
	if err != nil {
		return err
	}
	lookup := accountLookupName(account)
	if lookup != account {
		host, err := windows.ComputerName()
		if err != nil {
			return fmt.Errorf("read the computer name: %w", err)
		}
		// An unqualified name may resolve to a well-known or domain account.
		lookup = host + `\` + lookup
	}
	sid, _, accType, err := windows.LookupSID("", lookup)
	if err != nil {
		return fmt.Errorf("look up the SID of %s: %w", account, err)
	}
	if accType != windows.SidTypeUser {
		return fmt.Errorf("%s is not a user account", account)
	}
	installDir, dataDir, err := elevatedInputDirs(os.Getenv("ProgramFiles"), os.Getenv("ProgramData"))
	if err != nil {
		return err
	}
	for _, dir := range []string{installDir, dataDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
		if err := requireTrustedOwner(dir); err != nil {
			return err
		}
	}
	if err := restrictDirectory(dataDir, elevatedInputDataSDDL(sid.String())); err != nil {
		return fmt.Errorf("restrict %s: %w", dataDir, err)
	}
	exePath, err := installBinary(installDir)
	if err != nil {
		return err
	}

	s, err := m.CreateService(winsvc.ElevatedInputName, exePath, mgr.Config{
		DisplayName: elevatedInputDisplayName,
		Description: elevatedInputDescription,
		StartType:   mgr.StartAutomatic,
	}, agent.ElevatedInputServiceArg)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()
	env := elevatedInputEnv(sid.String(), agentExe, joinWindowsPath(dataDir, "service.log"))
	if err := configureService(s, winsvc.ElevatedInputName, env); err != nil {
		if deleteErr := s.Delete(); deleteErr != nil {
			err = errors.Join(err, fmt.Errorf("remove the half-installed service: %w", deleteErr))
		}
		return err
	}
	fmt.Printf("installed service %s running %s for %s\n", winsvc.ElevatedInputName, exePath, account)
	if err := winsvc.Start(s, serviceWaitTimeout); err != nil {
		return fmt.Errorf("the service is installed but did not start (see %s): %w", joinWindowsPath(dataDir, "service.log"), err)
	}
	fmt.Printf("service %s is running; the Agent's own service was not changed\n", winsvc.ElevatedInputName)
	return nil
}

// installedAgentAccount reads the account and executable of the installed
// Agent service, which must run as a user account.
func installedAgentAccount(m *mgr.Mgr) (account, exe string, err error) {
	s, err := m.OpenService(winsvc.Name)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return "", "", fmt.Errorf("the Agent service %s is not installed: install it with --account user first", winsvc.Name)
		}
		return "", "", fmt.Errorf("open service %s: %w", winsvc.Name, err)
	}
	defer s.Close()
	config, err := s.Config()
	if err != nil {
		return "", "", fmt.Errorf("read the configuration of service %s: %w", winsvc.Name, err)
	}
	account = config.ServiceStartName
	if account == "" || strings.EqualFold(account, "LocalSystem") || strings.EqualFold(account, systemAccountName) {
		return "", "", fmt.Errorf("the Agent service %s runs as LocalSystem: the elevated input component is for user-account Agents", winsvc.Name)
	}
	if exe = installedExecutable(s); exe == "" {
		return "", "", fmt.Errorf("cannot read the executable path of service %s", winsvc.Name)
	}
	return account, exe, nil
}

// requireTrustedOwner refuses a directory that an unprivileged account owns.
// It also refuses a reparse point or a non-directory: the owner of a link's
// target says nothing about who controls the link, and a redirect would steer
// the SYSTEM service's log file.
func requireTrustedOwner(dir string) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is a link or not a directory, whose target the owner check would not describe: remove it and run the command again", dir)
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("read the owner of %s: %w", dir, err)
	}
	for _, kind := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		if trusted, err := windows.CreateWellKnownSid(kind); err == nil && owner.Equals(trusted) {
			return nil
		}
	}
	return fmt.Errorf("%s is owned by %s, not by SYSTEM or Administrators: remove it and run the command again", dir, owner)
}

// restrictDirectory replaces the DACL of dir with sddl, protected from
// inheritance.
func restrictDirectory(dir, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// runUninstallElevatedInput stops and deletes only the elevated input service.
// The Agent service, the resident helper and its logon registration are not
// touched, and the program and data directories are left in place.
func runUninstallElevatedInput(args []string) error {
	if err := parseElevatedInputArgs("uninstall-elevated-input", args); err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect to the service control manager: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(winsvc.ElevatedInputName)
	if err != nil {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return fmt.Errorf("service %s is not installed", winsvc.ElevatedInputName)
		}
		return fmt.Errorf("open service %s: %w", winsvc.ElevatedInputName, err)
	}
	defer s.Close()
	if err := winsvc.Stop(s, serviceWaitTimeout); err != nil {
		return err
	}
	if err := s.Delete(); err != nil {
		return fmt.Errorf("delete service %s: %w", winsvc.ElevatedInputName, err)
	}
	fmt.Printf("removed service %s; the install and data directories were left in place and the Agent was not changed\n", winsvc.ElevatedInputName)
	return nil
}
