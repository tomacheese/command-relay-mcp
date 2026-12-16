package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func TestScreenPipeNameAndSDDL(t *testing.T) {
	if got, want := screenPipeName(3), `\\.\pipe\command-relay-screen-3`; got != want {
		t.Errorf("screenPipeName(3) = %q, want %q", got, want)
	}
	if got, want := screenPipeSDDL("S-1-5-21-1-2-3-1001"), "D:P(A;;GA;;;S-1-5-21-1-2-3-1001)(A;;GA;;;SY)"; got != want {
		t.Errorf("screenPipeSDDL = %q, want %q", got, want)
	}
}

func TestScreenRequestRoundTrip(t *testing.T) {
	for _, p := range []screenParams{
		{Monitor: "primary", MaxWidth: 1920, Format: "jpeg", Quality: 80},
		{Monitor: "1", MaxWidth: 160, Format: "jpeg", Quality: 1},
		{Monitor: "0", MaxWidth: 7680, Format: "png"},
	} {
		line := encodeScreenRequest(p)
		if line[len(line)-1] != '\n' {
			t.Errorf("request %q does not end with a newline", line)
		}
		got, rpcErr := parseScreenRequest(line)
		if rpcErr != nil {
			t.Fatalf("parseScreenRequest(%q): %v", line, rpcErr)
		}
		if got != p {
			t.Errorf("round trip = %+v, want %+v", got, p)
		}
	}
}

func TestParseScreenRequestRejects(t *testing.T) {
	cases := []struct{ name, line, msg string }{
		{"bad monitor", `{"monitor":"x"}`, `monitor must be "primary" or a non-negative index, got "x"`},
		{"width too small", `{"max_width":10}`, "max_width must be 160 to 7680, got 10"},
		{"bad format", `{"format":"gif"}`, `format must be "jpeg" or "png", got "gif"`},
		{"quality with png", `{"format":"png","quality":50}`, "quality applies to jpeg only, got 50 with png"},
		{"unknown field", `{"monitor":"primary","path":"C:\\x"}`, `invalid screen request: json: unknown field "path"`},
		{"trailing data", `{"monitor":"primary"} {}`, "invalid screen request: unexpected data after the JSON document"},
		{"not json", `monitor`, "invalid screen request: invalid character 'm' looking for beginning of value"},
		{"oversize", `{"monitor":"` + strings.Repeat("1", 1100) + `"}`, "screen request is 1114 bytes, above the 1024 byte limit"},
	}
	for _, c := range cases {
		p, rpcErr := parseScreenRequest([]byte(c.line))
		if rpcErr == nil {
			t.Errorf("%s: accepted %+v", c.name, p)
			continue
		}
		if rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != c.msg {
			t.Errorf("%s: error = %s: %q, want invalid_request: %q", c.name, rpcErr.Code, rpcErr.Message, c.msg)
		}
		if p != (screenParams{}) {
			t.Errorf("%s: returned params %+v with an error", c.name, p)
		}
	}
}

func TestScreenRunCommand(t *testing.T) {
	exe := `C:\Program Files\Command Relay\command-relay-agent.exe`
	value := screenRunCommand(exe)
	if want := `"C:\Program Files\Command Relay\command-relay-agent.exe" --screen-capture-resident`; value != want {
		t.Errorf("screenRunCommand = %q, want %q", value, want)
	}
	if got, ok := screenRunCommandExe(value); !ok || got != exe {
		t.Errorf("screenRunCommandExe = %q, %v, want %q, true", got, ok, exe)
	}
	for _, bad := range []string{``, `C:\a.exe --screen-capture-resident`, `"C:\a.exe"`, `"C:\a.exe" --other`, `"" --screen-capture-resident`} {
		if got, ok := screenRunCommandExe(bad); ok {
			t.Errorf("screenRunCommandExe(%q) = %q, true, want false", bad, got)
		}
	}
}

func TestShouldRestartResident(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	start := fileIdentity{Size: 100, ModTime: t0}
	cases := []struct {
		name string
		now  fileIdentity
		err  error
		want bool
	}{
		{"unchanged", start, nil, false},
		{"size changed", fileIdentity{Size: 101, ModTime: t0}, nil, true},
		{"mtime changed", fileIdentity{Size: 100, ModTime: t0.Add(time.Second)}, nil, true},
		{"stat error during the rename gap", fileIdentity{}, errors.New("not found"), false},
	}
	for _, c := range cases {
		if got := shouldRestartResident(start, c.now, c.err); got != c.want {
			t.Errorf("%s: shouldRestartResident = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWatchResidentExecutableRestartsOnceOnReplacementAndStops(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "agent.exe")
	if err := os.WriteFile(exe, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	restarts, stops := make(chan struct{}, 8), make(chan struct{}, 8)
	failFirst := true
	go watchResidentExecutable(context.Background(), exe, 5*time.Millisecond, func() error {
		restarts <- struct{}{}
		if failFirst {
			failFirst = false
			return errors.New("start failed")
		}
		return nil
	}, func() { stops <- struct{}{} })

	select {
	case <-restarts:
		t.Fatal("restarted before the executable changed")
	case <-time.After(40 * time.Millisecond):
	}
	if err := os.WriteFile(exe, []byte("version two"), 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-restarts:
		case <-time.After(2 * time.Second):
			t.Fatalf("restart attempt %d did not happen (a failed restart must be retried)", i+1)
		}
	}
	select {
	case <-stops:
	case <-time.After(2 * time.Second):
		t.Fatal("stop was not called after the successful restart")
	}
	select {
	case <-restarts:
		t.Fatal("restarted again after a successful restart")
	case <-time.After(40 * time.Millisecond):
	}
}

func TestWatchResidentExecutableStopsWithContext(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "agent.exe")
	if err := os.WriteFile(exe, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		watchResidentExecutable(ctx, exe, 5*time.Millisecond, func() error { t.Error("restart called"); return nil }, func() {})
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the watch did not end when the context was cancelled")
	}
}

func TestSameExecutableIgnoresCase(t *testing.T) {
	if !sameExecutable(`C:\Program Files\Agent\agent.exe`, `c:\program files\agent\AGENT.EXE`) {
		t.Error("paths that differ only in case must match")
	}
	if sameExecutable(`C:\Program Files\Agent\agent.exe`, `C:\Program Files\Agent\other.exe`) {
		t.Error("different executables must not match")
	}
}

func TestScreenCaptureReason(t *testing.T) {
	exe := `C:\Program Files\Command Relay\command-relay-agent.exe`
	const notRegistered = "the screen and input helper is not registered: reinstall the service with --account user"
	cases := []struct {
		name        string
		localSystem bool
		value       string
		err         error
		want        string
	}{
		{"LocalSystem needs no registration", true, "", errors.New("missing"), ""},
		{"registered", false, screenRunCommand(exe), nil, ""},
		{"registered, different case", false, screenRunCommand(strings.ToUpper(exe)), nil, ""},
		{"value missing", false, "", errors.New("not found"), notRegistered},
		{"another executable", false, screenRunCommand(`D:\other\agent.exe`), nil, notRegistered},
		{"unexpected shape", false, `C:\a.exe`, nil, notRegistered},
	}
	for _, c := range cases {
		if got := screenCaptureReason(c.localSystem, c.value, c.err, exe); got != c.want {
			t.Errorf("%s: reason = %q, want %q", c.name, got, c.want)
		}
	}
}
