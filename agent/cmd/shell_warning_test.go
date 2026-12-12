package main

import "testing"

func TestCmdShellWarning(t *testing.T) {
	cases := []struct {
		goos  string
		shell []string
		warn  bool
	}{
		{"windows", []string{"cmd.exe", "/d", "/c"}, true},
		{"windows", []string{"CMD"}, true},
		{"linux", []string{"cmd.exe"}, false},
		{"windows", []string{"pwsh"}, false},
		{"windows", nil, false},
	}
	for _, c := range cases {
		if got := cmdShellWarning(c.goos, c.shell) != ""; got != c.warn {
			t.Errorf("cmdShellWarning(%q, %q) warns = %v, want %v", c.goos, c.shell, got, c.warn)
		}
	}
}
