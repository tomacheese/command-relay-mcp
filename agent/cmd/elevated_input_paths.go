package main

import (
	"errors"
	"fmt"
	"strings"

	"command-relay-mcp/agent"
)

const (
	elevatedInputDirName = "Command Relay Elevated Input"

	elevatedInputDisplayName = "Command Relay Elevated Input"

	elevatedInputDescription = "Optional LocalSystem component of the Command Relay Agent: delivers GUI input to windows above medium integrity, such as credential dialogs, for the Agent's own account only."
)

// elevatedInputDirs returns where the component's binary and its log live. The
// binary sits under Program Files so unprivileged users cannot replace a file
// that runs as SYSTEM.
func elevatedInputDirs(programFiles, programData string) (installDir, dataDir string, err error) {
	if programFiles == "" || programData == "" {
		return "", "", errors.New("ProgramFiles and ProgramData must be set")
	}
	return joinWindowsPath(programFiles, elevatedInputDirName), joinWindowsPath(programData, elevatedInputDirName), nil
}

// elevatedInputEnv builds the KEY=VALUE entries stored as the service's
// environment: the trust configuration and the log file path.
func elevatedInputEnv(allowedSID, agentExe, logPath string) []string {
	return []string{
		agent.ElevatedInputEnvSID + "=" + allowedSID,
		agent.ElevatedInputEnvAgentExe + "=" + agentExe,
		"LOG_FILE_PATH=" + logPath,
	}
}

// parseElevatedInputArgs accepts no arguments: the component is configured
// from the installed Agent service, never from flags.
func parseElevatedInputArgs(subcommand string, args []string) error {
	if len(args) != 0 {
		return fmt.Errorf("%s takes no arguments, got %q", subcommand, args[0])
	}
	return nil
}

// elevatedInputDataSDDL lets only SYSTEM and administrators write the data
// directory and lets the Agent's account read the log; it is not inherited
// from ProgramData, where every user may create files.
func elevatedInputDataSDDL(allowedSID string) string {
	return "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FR;;;" + allowedSID + ")"
}

// accountLookupName turns the account name the SCM stores for a local account
// (`.\name`) into one the SID lookup accepts. Names with a domain or in UPN
// form are kept.
func accountLookupName(serviceStartName string) string {
	return strings.TrimPrefix(serviceStartName, `.\`)
}
