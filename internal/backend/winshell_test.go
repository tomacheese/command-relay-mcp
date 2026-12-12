package backend

import (
	"encoding/base64"
	"reflect"
	"testing"
	"unicode/utf16"
)

func TestIsPowerShell(t *testing.T) {
	cases := map[string]bool{
		"pwsh":                                   true,
		"powershell":                             true,
		`C:\Program Files\PowerShell\7\pwsh.exe`: true,
		`C:\Windows\System32\WindowsPowerShell\v1.0\PowerShell.EXE`: true,
		"cmd":                         false,
		`C:\Windows\System32\cmd.exe`: false,
		"/bin/bash":                   false,
		"pwsh-preview":                false,
	}
	for shell, want := range cases {
		if got := isPowerShell(shell); got != want {
			t.Errorf("isPowerShell(%q) = %v, want %v", shell, got, want)
		}
	}
}

func decodeEncodedCommand(t *testing.T, encoded string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if len(raw)%2 != 0 {
		t.Fatalf("UTF-16LE payload has odd length %d", len(raw))
	}
	units := make([]uint16, len(raw)/2)
	for i := range units {
		units[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	return string(utf16.Decode(units))
}

func TestPowerShellArgs(t *testing.T) {
	args := powerShellArgs([]string{"-ExecutionPolicy", "Bypass"}, "Write-Output 'こんにちは'")
	want := []string{"-ExecutionPolicy", "Bypass", "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand"}
	if len(args) != len(want)+1 || !reflect.DeepEqual(args[:len(want)], want) {
		t.Fatalf("args = %q", args)
	}
	script := decodeEncodedCommand(t, args[len(args)-1])
	wantScript := "$ProgressPreference='SilentlyContinue';[Console]::InputEncoding=[Console]::OutputEncoding=$OutputEncoding=[System.Text.UTF8Encoding]::new($false);Write-Output 'こんにちは'"
	if script != wantScript {
		t.Fatalf("script = %q, want %q", script, wantScript)
	}
}

func TestQuoteWindowsArg(t *testing.T) {
	cases := map[string]string{
		"":                       `""`,
		"plain":                  "plain",
		`C:\Program Files\x.exe`: `"C:\Program Files\x.exe"`,
		`say "hi"`:               `"say \"hi\""`,
		`trailing\ `:             `"trailing\ "`,
		`ends with space\\ `:     `"ends with space\\ "`,
		`a b\`:                   `"a b\\"`,
		`quote\"here and`:        `"quote\\\"here and"`,
	}
	for in, want := range cases {
		if got := quoteWindowsArg(in); got != want {
			t.Errorf("quoteWindowsArg(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestRawCommandLine(t *testing.T) {
	got := rawCommandLine(`C:\Windows\System32\cmd.exe`, []string{"/d", "/c"}, `echo "a & b" && dir`)
	want := `C:\Windows\System32\cmd.exe /d /c echo "a & b" && dir`
	if got != want {
		t.Fatalf("rawCommandLine = %s, want %s", got, want)
	}

	got = rawCommandLine(`C:\Program Files\Shell\sh.exe`, nil, "")
	want = `"C:\Program Files\Shell\sh.exe"`
	if got != want {
		t.Fatalf("rawCommandLine = %s, want %s", got, want)
	}
}

func TestIsCmdShell(t *testing.T) {
	cases := map[string]bool{
		"cmd":                         true,
		"CMD.EXE":                     true,
		`C:\Windows\System32\cmd.exe`: true,
		"C:/Windows/System32/cmd.exe": true,
		"pwsh":                        false,
		"powershell":                  false,
		"/bin/bash":                   false,
		"cmdx":                        false,
		"mycmd.exe":                   false,
		"":                            false,
	}
	for shell, want := range cases {
		if got := IsCmdShell(shell); got != want {
			t.Errorf("IsCmdShell(%q) = %v, want %v", shell, got, want)
		}
	}
}
