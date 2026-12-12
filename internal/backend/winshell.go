package backend

import (
	"encoding/base64"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// powerShellPreamble is prepended to every command run through PowerShell.
// It forces UTF-8 for console input and output and for native command
// output, so Japanese text is not mangled by legacy code pages, and silences
// the progress stream, which Windows PowerShell 5.1 otherwise serializes as
// CLIXML onto stderr when its output is redirected.
const powerShellPreamble = "$ProgressPreference='SilentlyContinue';[Console]::InputEncoding=[Console]::OutputEncoding=$OutputEncoding=[System.Text.UTF8Encoding]::new($false);"

// isPowerShell reports whether shellPath names PowerShell 7 (pwsh) or
// Windows PowerShell, ignoring case, directory and an optional .exe suffix.
func isPowerShell(shellPath string) bool {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(shellPath, `\`, "/")))
	base = strings.TrimSuffix(base, ".exe")
	return base == "pwsh" || base == "powershell"
}

// IsCmdShell reports whether shellPath names cmd.exe, ignoring case,
// directory and an optional .exe suffix.
func IsCmdShell(shellPath string) bool {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(shellPath, `\`, "/")))
	return strings.TrimSuffix(base, ".exe") == "cmd"
}

// powerShellArgs returns the arguments that run command in PowerShell with
// UTF-8 console encoding. -EncodedCommand carries the script as base64
// UTF-16LE, which avoids every Windows command-line quoting hazard.
func powerShellArgs(extra []string, command string) []string {
	return powerShellArgsWithPreamble(extra, command, powerShellPreamble)
}

// constrainedLanguagePreamble is the part of powerShellPreamble that works in
// ConstrainedLanguage mode, which is what PowerShell runs in inside an
// AppContainer. The UTF-8 console setup constructs a .NET type, which that
// mode rejects with an error on every start, so output stays in the console's
// own code page there.
const constrainedLanguagePreamble = "$ProgressPreference='SilentlyContinue';"

func powerShellArgsWithPreamble(extra []string, command, preamble string) []string {
	units := utf16.Encode([]rune(preamble + command))
	raw := make([]byte, 0, len(units)*2)
	for _, u := range units {
		raw = append(raw, byte(u), byte(u>>8))
	}
	args := append([]string{}, extra...)
	return append(args, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))
}

// quoteWindowsArg quotes s using the MSVCRT argument rules: only arguments
// that are empty or contain a space, tab or double quote are wrapped, and
// backslashes are doubled only where they precede a quote.
func quoteWindowsArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, r := range s {
		switch r {
		case '\\':
			backslashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, backslashes*2+1))
			b.WriteByte('"')
			backslashes = 0
		default:
			b.WriteString(strings.Repeat(`\`, backslashes))
			backslashes = 0
			b.WriteRune(r)
		}
	}
	b.WriteString(strings.Repeat(`\`, backslashes*2))
	b.WriteByte('"')
	return b.String()
}

// rawCommandLine builds the command line for a non-PowerShell shell such as
// "cmd /c": the shell and its arguments are quoted, and command is appended
// verbatim because cmd.exe does not follow the MSVCRT quoting rules that
// os/exec applies to arguments.
func rawCommandLine(shell string, args []string, command string) string {
	parts := make([]string, 0, len(args)+2)
	parts = append(parts, quoteWindowsArg(shell))
	for _, a := range args {
		parts = append(parts, quoteWindowsArg(a))
	}
	if command != "" {
		parts = append(parts, command)
	}
	return strings.Join(parts, " ")
}
