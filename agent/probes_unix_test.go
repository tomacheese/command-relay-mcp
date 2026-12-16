//go:build !windows

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// fakeSudo puts a sudo script first on PATH and returns the file that records
// one line per invocation together with its arguments.
func fakeSudo(t *testing.T, body string) (calls string) {
	t.Helper()
	dir := t.TempDir()
	calls = filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + calls + "\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
	return calls
}

func callLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestCollectSudo(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		timeout time.Duration
		want    proto.Probe
	}{
		{"passwordless", "exit 0", 5 * time.Second, proto.Probe{Value: "available"}},
		{"password required", "echo 'sudo: a password is required' >&2; exit 1", 5 * time.Second, proto.Probe{Value: "unavailable", Reason: "sudo: a password is required"}},
		{"unexpected status", "exit 3", 5 * time.Second, proto.Probe{Value: "unknown", Reason: "sudo -n true: exit status 3"}},
		{"hangs", "sleep 30", 100 * time.Millisecond, proto.Probe{Value: "unknown", Reason: "sudo -n true did not finish within 10s"}},
	}
	for _, c := range cases {
		calls := fakeSudo(t, c.body)
		got := collectSudo(context.Background(), c.timeout)
		c.want.MeasuredAt = got.MeasuredAt
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
		if _, err := time.Parse(time.RFC3339, got.MeasuredAt); err != nil {
			t.Errorf("%s: measured_at %q: %v", c.name, got.MeasuredAt, err)
		}
		if lines := callLines(t, calls); len(lines) != 1 || lines[0] != "-n true" {
			t.Errorf("%s: sudo invocations = %q, want exactly one with the fixed arguments \"-n true\"", c.name, lines)
		}
	}
}

func TestCollectSudoNotFound(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	got := collectSudo(context.Background(), time.Second)
	if got.Value != proto.SudoUnavailable || got.Reason != "sudo not found on PATH" {
		t.Fatalf("got %+v, want unavailable: sudo not found on PATH", got)
	}
}

func TestProberDoesNotRunSudoOutsideMeasurement(t *testing.T) {
	calls := fakeSudo(t, "exit 0")
	p := NewProber(CollectProbes)
	p.Measure(context.Background())
	for range 20 {
		_ = p.Snapshot()
	}
	if got := len(callLines(t, calls)); got != 1 {
		t.Fatalf("sudo runs after Measure and reads = %d, want 1", got)
	}
	p.Measure(context.Background())
	if got := len(callLines(t, calls)); got != 2 {
		t.Fatalf("sudo runs after a refresh = %d, want 2", got)
	}
	if got := p.Snapshot(); got.Sudo == nil || got.Sudo.Value != proto.SudoAvailable || got.InteractiveSession != nil || got.ScreenCaptureScope != nil {
		t.Fatalf("snapshot = %+v, want only sudo available", got)
	}
}
