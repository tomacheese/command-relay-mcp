package agent

import "os/exec"

// defaultShellSpec prefers PowerShell 7 (pwsh) and falls back to the in-box
// Windows PowerShell. The path is quoted so install locations containing
// spaces survive parseShellCommand.
func defaultShellSpec() string {
	for _, name := range []string{"pwsh", "powershell"} {
		if path, err := exec.LookPath(name); err == nil {
			return `"` + path + `"`
		}
	}
	return "powershell"
}
