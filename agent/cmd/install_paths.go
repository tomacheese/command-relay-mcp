package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

const (
	accountSystem = "system"
	accountUser   = "user"

	installDirName = "command-relay-agent"
)

const (
	systemSID         = "S-1-5-18"
	systemAccountName = `NT AUTHORITY\SYSTEM`
)

// invokingUserName returns the account name to compare against --user and to
// show in errors. os/user resolves the SYSTEM SID to the machine account,
// which is not a name an operator can pass.
func invokingUserName(uid, username string) string {
	if uid == systemSID {
		return systemAccountName
	}
	return username
}

// installOptions are the parsed flags of the install subcommand.
type installOptions struct {
	Account     string
	User        string
	PasswordEnv string
}

// parseInstallFlags parses `install --account system|user [--user NAME]
// [--password-env VAR]`. The password is read from an environment variable,
// never from the command line, so it does not appear in process listings.
func parseInstallFlags(args []string) (installOptions, error) {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts installOptions
	fs.StringVar(&opts.Account, "account", accountSystem, "")
	fs.StringVar(&opts.User, "user", "", "")
	fs.StringVar(&opts.PasswordEnv, "password-env", "", "")
	if err := fs.Parse(args); err != nil {
		return installOptions{}, err
	}
	if fs.NArg() != 0 {
		return installOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	switch opts.Account {
	case accountSystem:
		if opts.User != "" || opts.PasswordEnv != "" {
			return installOptions{}, errors.New("--user and --password-env are only valid with --account user")
		}
	case accountUser:
		if opts.PasswordEnv == "" {
			return installOptions{}, errors.New("--account user requires --password-env, the name of an environment variable holding the account password")
		}
	default:
		return installOptions{}, fmt.Errorf("--account must be %q or %q, got %q", accountSystem, accountUser, opts.Account)
	}
	return opts, nil
}

// uninstallOptions are the parsed flags of the uninstall subcommand.
type uninstallOptions struct {
	PurgeData bool
}

// parseUninstallFlags parses `uninstall [--purge-data]`.
func parseUninstallFlags(args []string) (uninstallOptions, error) {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts uninstallOptions
	fs.BoolVar(&opts.PurgeData, "purge-data", false, "")
	if err := fs.Parse(args); err != nil {
		return uninstallOptions{}, err
	}
	if fs.NArg() != 0 {
		return uninstallOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return opts, nil
}

// installDirs returns where the service binary and the data (history
// database, log file) live. The LocalSystem install directory sits under
// Program Files so unprivileged users cannot replace a binary that runs as
// SYSTEM; a user-account install stays inside that user's own profile.
func installDirs(account, programFiles, programData, localAppData string) (installDir, dataDir string, err error) {
	switch account {
	case accountSystem:
		if programFiles == "" || programData == "" {
			return "", "", errors.New("ProgramFiles and ProgramData must be set")
		}
		return joinWindowsPath(programFiles, installDirName), joinWindowsPath(programData, installDirName), nil
	case accountUser:
		if localAppData == "" {
			return "", "", errors.New("LOCALAPPDATA must be set")
		}
		root := joinWindowsPath(localAppData, installDirName)
		return joinWindowsPath(root, "bin"), joinWindowsPath(root, "data"), nil
	default:
		return "", "", fmt.Errorf("unknown account type %q", account)
	}
}

func joinWindowsPath(dir, name string) string {
	return strings.TrimRight(dir, `\/`) + `\` + name
}

// serviceEnvKeys are the Agent settings copied from the installing
// process's environment into the service's registry environment.
var serviceEnvKeys = []string{
	"DEVICE_ID", "DEVICE_SECRET", "GATEWAY_URL", "DEVICE_SECRET_2", "GATEWAY_URL_2", "DEFAULT_SHELL",
	"STDOUT_BUFFER_BYTES", "STDERR_BUFFER_BYTES", "FINISHED_PROCESS_TTL", "HISTORY_RETENTION",
	"AUTO_UPDATE_ENABLED", "AUTO_UPDATE_INTERVAL", "AUTO_UPDATE_RELEASES_URL", "HISTORY_DB_PATH", "LOG_FILE_PATH",
	"COMMAND_READ_ROOTS",
}

var requiredServiceEnvKeys = []string{"DEVICE_ID", "DEVICE_SECRET", "GATEWAY_URL"}

// presentServiceEnv returns the non-empty Agent settings of an
// os.Environ()-style slice keyed by upper-cased name, and fails when a
// required one is missing or the Agent would ignore the second Gateway.
func presentServiceEnv(environ []string) (map[string]string, error) {
	present := map[string]string{}
	for _, entry := range environ {
		key, value, ok := strings.Cut(entry, "=")
		if ok && value != "" {
			present[strings.ToUpper(key)] = value
		}
	}
	for _, key := range requiredServiceEnvKeys {
		if present[key] == "" {
			return nil, fmt.Errorf("required env var %s not set", key)
		}
	}
	if second := present["GATEWAY_URL_2"]; second != "" {
		if present["DEVICE_SECRET_2"] == "" {
			return nil, errors.New("GATEWAY_URL_2 is set without DEVICE_SECRET_2")
		}
		if second == present["GATEWAY_URL"] {
			return nil, errors.New("GATEWAY_URL_2 must differ from GATEWAY_URL")
		}
	}
	return present, nil
}

// serviceEnv builds the KEY=VALUE entries stored as the service's
// environment. environ is os.Environ()-style. HISTORY_DB_PATH and
// LOG_FILE_PATH default to files in dataDir because a service has no usable
// working directory and no console.
func serviceEnv(environ []string, dataDir string) ([]string, error) {
	present, err := presentServiceEnv(environ)
	if err != nil {
		return nil, err
	}
	if present["HISTORY_DB_PATH"] == "" {
		present["HISTORY_DB_PATH"] = joinWindowsPath(dataDir, "history.db")
	}
	if present["LOG_FILE_PATH"] == "" {
		present["LOG_FILE_PATH"] = joinWindowsPath(dataDir, "agent.log")
	}
	var env []string
	for _, key := range serviceEnvKeys {
		if value := present[key]; value != "" {
			env = append(env, key+"="+value)
		}
	}
	return env, nil
}

// envEntry returns the value of the first name=value entry, or "".
func envEntry(env []string, name string) string {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}
