package agent

import (
	"path/filepath"
	"strings"
	"testing"
)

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
