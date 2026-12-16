package backend

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func testWindowsShells() map[string][]string {
	shells := map[string][]string{"powershell": {"powershell"}}
	if path, err := exec.LookPath("pwsh"); err == nil {
		shells["pwsh"] = []string{path}
	}
	return shells
}

func runToCompletion(t *testing.T, b ProcessBackend, opts StartOptions) (stdout string, exit ExitResult) {
	t.Helper()
	h, err := b.Start(opts)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	out, _ := io.ReadAll(h.Stdout())
	exit = h.Wait()
	h.CloseIO()
	return string(out), exit
}

func TestWindowsBackend_EchoAndExitCode(t *testing.T) {
	for name, shell := range testWindowsShells() {
		t.Run(name, func(t *testing.T) {
			b := NewWindowsBackend(shell)
			out, exit := runToCompletion(t, b, StartOptions{Command: "Write-Output hello; exit 7"})
			if strings.TrimSpace(out) != "hello" {
				t.Fatalf("stdout = %q", out)
			}
			if exit.Err != nil || exit.ExitCode != 7 {
				t.Fatalf("exit = %+v, want code 7", exit)
			}
		})
	}
}

func TestWindowsBackend_JapaneseRoundTrip(t *testing.T) {
	for name, shell := range testWindowsShells() {
		t.Run(name, func(t *testing.T) {
			b := NewWindowsBackend(shell)
			out, _ := runToCompletion(t, b, StartOptions{Command: "Write-Output 'こんにちは世界'"})
			if strings.TrimSpace(out) != "こんにちは世界" {
				t.Fatalf("stdout = %q", out)
			}
		})
	}
}

func TestWindowsBackend_CwdAndEnv(t *testing.T) {
	dir := t.TempDir()
	b := NewWindowsBackend([]string{"powershell"})
	out, _ := runToCompletion(t, b, StartOptions{
		Command: "(Get-Location).Path; $env:RELAY_TEST_VALUE",
		Cwd:     dir,
		Env:     map[string]string{"RELAY_TEST_VALUE": "from-env"},
	})
	lines := strings.Fields(strings.ReplaceAll(out, "\r\n", "\n"))
	if len(lines) != 2 || lines[1] != "from-env" {
		t.Fatalf("stdout = %q, want cwd %q then from-env", out, dir)
	}
	// The temp directory may be spelled with 8.3 short names (RUNNER~1) while
	// PowerShell reports the long form, so compare the directories themselves.
	want, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(lines[0])
	if err != nil || !os.SameFile(want, got) {
		t.Fatalf("cwd = %q (err %v), want the same directory as %q", lines[0], err, dir)
	}
}

func TestWindowsBackend_RawShellCommandLine(t *testing.T) {
	b := NewWindowsBackend([]string{os.Getenv("ComSpec"), "/d", "/c"})
	out, exit := runToCompletion(t, b, StartOptions{Command: `echo "a & b"`})
	if strings.TrimSpace(out) != `"a & b"` || exit.ExitCode != 0 {
		t.Fatalf("stdout = %q, exit = %+v", out, exit)
	}
}

func processExists(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

const spawnChildAndSleep = `$p = Start-Process powershell -ArgumentList '-NoProfile','-Command','Start-Sleep 60' -PassThru -WindowStyle Hidden; Write-Output $p.Id; Start-Sleep 60`

func startTreeAndReadChildPID(t *testing.T) (ProcessHandle, int) {
	t.Helper()
	h, err := NewWindowsBackend([]string{"powershell"}).Start(StartOptions{Command: spawnChildAndSleep})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	line := make([]byte, 0, 16)
	buf := make([]byte, 1)
	for {
		if _, err := h.Stdout().Read(buf); err != nil {
			t.Fatalf("read child pid: %v", err)
		}
		if buf[0] == '\n' {
			break
		}
		line = append(line, buf[0])
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(line)))
	if err != nil {
		t.Fatalf("child pid %q: %v", line, err)
	}
	return h, pid
}

func TestWindowsBackend_TerminateKillsWholeTree(t *testing.T) {
	h, childPID := startTreeAndReadChildPID(t)
	if !processExists(childPID) {
		t.Fatalf("child %d should be running before Terminate", childPID)
	}

	if _, err := h.Terminate(500); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	h.Wait()
	h.CloseIO()

	if !waitUntil(t, 5*time.Second, func() bool { return !processExists(childPID) }) {
		t.Fatalf("child %d survived Terminate", childPID)
	}
	if processExists(h.OSPID()) {
		t.Fatalf("shell %d survived Terminate", h.OSPID())
	}
}

func TestWindowsBackend_BackgroundedDescendantSurvivesShellExit(t *testing.T) {
	h, err := NewWindowsBackend([]string{"powershell"}).Start(StartOptions{
		Command: `$p = Start-Process powershell -ArgumentList '-NoProfile','-Command','Start-Sleep 60' -PassThru -WindowStyle Hidden; Write-Output $p.Id`,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	out, _ := io.ReadAll(h.Stdout())
	childPID, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("child pid %q: %v", out, err)
	}
	h.Wait()
	h.CloseIO()

	if !processExists(childPID) {
		t.Fatalf("descendant %d should outlive the shell until Terminate", childPID)
	}
	if _, err := h.Terminate(100); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if !waitUntil(t, 5*time.Second, func() bool { return !processExists(childPID) }) {
		t.Fatalf("descendant %d survived Terminate", childPID)
	}
}

func TestWindowsBackend_TerminateAfterExitIsNoop(t *testing.T) {
	h, err := NewWindowsBackend([]string{"powershell"}).Start(StartOptions{Command: "exit 0"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	io.Copy(io.Discard, h.Stdout())
	h.Wait()
	h.CloseIO()
	if _, err := h.Terminate(100); err != nil {
		t.Fatalf("Terminate after exit: %v", err)
	}
}
