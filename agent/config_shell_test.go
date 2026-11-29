package agent

import (
	"reflect"
	"testing"
)

func TestParseShellCommand(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []string
	}{
		{"plain", "/bin/bash -lc", []string{"/bin/bash", "-lc"}},
		{"extra whitespace", "  /bin/sh   -c  ", []string{"/bin/sh", "-c"}},
		{"double quoted path with spaces", `"C:\Program Files\PowerShell\7\pwsh.exe" -NoProfile`, []string{`C:\Program Files\PowerShell\7\pwsh.exe`, "-NoProfile"}},
		{"single quoted token", `sh -c 'echo hi there'`, []string{"sh", "-c", "echo hi there"}},
		{"quote inside token", `a"b c"d`, []string{"ab cd"}},
		{"empty quoted token", `a "" b`, []string{"a", "", "b"}},
		{"backslashes are literal", `C:\tools\sh.exe -c`, []string{`C:\tools\sh.exe`, "-c"}},
		{"empty string", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseShellCommand(c.input)
			if err != nil {
				t.Fatalf("parseShellCommand(%q): %v", c.input, err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("parseShellCommand(%q) = %q, want %q", c.input, got, c.want)
			}
		})
	}
}

func TestParseShellCommand_UnterminatedQuote(t *testing.T) {
	_, err := parseShellCommand(`"C:\Program Files\pwsh.exe -NoProfile`)
	want := `unterminated quote in shell command "\"C:\\Program Files\\pwsh.exe -NoProfile"`
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestLoadConfig_InvalidShellFallsBackToDefault(t *testing.T) {
	t.Setenv("DEFAULT_SHELL", `"unterminated`)
	assertPlatformDefaultShell(t, LoadConfig().DefaultShell)
}

func TestLoadConfig_ReadsAutoUpdateReleasesURL(t *testing.T) {
	t.Setenv("AUTO_UPDATE_RELEASES_URL", "http://127.0.0.1:9/latest")
	if got := LoadConfig().AutoUpdateReleasesURL; got != "http://127.0.0.1:9/latest" {
		t.Fatalf("AutoUpdateReleasesURL = %q", got)
	}
}

func TestLoadConfig_ReadsLogFilePath(t *testing.T) {
	t.Setenv("LOG_FILE_PATH", "/var/log/agent.log")
	if got := LoadConfig().LogFilePath; got != "/var/log/agent.log" {
		t.Fatalf("LogFilePath = %q", got)
	}
}
