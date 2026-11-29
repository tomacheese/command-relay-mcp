package agent

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultShell_PrefersPwshOverWindowsPowerShell(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh is not installed on this machine")
	}
	got := loadDefaultShell()
	if len(got) != 1 || !strings.EqualFold(got[0], pwsh) {
		t.Fatalf("DefaultShell = %q, want the pwsh found on PATH %q", got, pwsh)
	}
}

func assertPlatformDefaultShell(t *testing.T, got []string) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("DefaultShell = %v, want a single PowerShell executable", got)
	}
	name := strings.ToLower(strings.TrimSuffix(filepath.Base(got[0]), filepath.Ext(got[0])))
	if name != "pwsh" && name != "powershell" {
		t.Fatalf("DefaultShell = %v, want pwsh or powershell", got)
	}
}
