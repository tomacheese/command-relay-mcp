package backend

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/windows"
)

const stopOnError = "$ErrorActionPreference='Stop';"

type sandboxRun struct {
	stdout, stderr string
	exitCode       int
	scratchDir     string
}

func newTestSandbox(t *testing.T) (ProcessBackend, *AppContainerProfile) {
	t.Helper()
	profile := testProfile(t)
	return NewAppContainerBackend([]string{testShellPath()}, profile), profile
}

// testShellPath is the shell the sandbox tests run commands with: Windows
// PowerShell unless RC_TEST_SHELL names another one (for example pwsh).
func testShellPath() string {
	if shell := os.Getenv("RC_TEST_SHELL"); shell != "" {
		return shell
	}
	return "powershell"
}

func runSandboxed(t *testing.T, b ProcessBackend, command string) sandboxRun {
	t.Helper()
	h, err := b.Start(StartOptions{Command: command})
	if err != nil {
		t.Fatalf("Start(%q): %v", command, err)
	}
	var stdout, stderr []byte
	done := make(chan struct{}, 2)
	go func() { stdout, _ = io.ReadAll(h.Stdout()); done <- struct{}{} }()
	go func() { stderr, _ = io.ReadAll(h.Stderr()); done <- struct{}{} }()
	res := h.Wait()
	<-done
	<-done
	h.CloseIO()
	if res.Err != nil {
		t.Fatalf("Wait(%q): %v", command, res.Err)
	}
	return sandboxRun{
		stdout: string(stdout), stderr: string(stderr), exitCode: res.ExitCode,
		scratchDir: h.(*appContainerHandle).scratchDir,
	}
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSandbox_ReadsGrantedRootButNotOthers(t *testing.T) {
	b, profile := newTestSandbox(t)
	granted, other := t.TempDir(), t.TempDir()
	grantedFile := writeFile(t, granted, "g.txt", "granted-content")
	otherFile := writeFile(t, other, "o.txt", "other-content")
	if err := GrantPathAccess(granted, profile.SID, ReadAccessMask, true); err != nil {
		t.Fatal(err)
	}

	run := runSandboxed(t, b, stopOnError+"Get-Content -Raw '"+grantedFile+"'")
	if run.exitCode != 0 || !strings.Contains(run.stdout, "granted-content") {
		t.Fatalf("granted read: exit %d, stdout %q, stderr %q", run.exitCode, run.stdout, run.stderr)
	}

	run = runSandboxed(t, b, stopOnError+"Get-Content -Raw '"+otherFile+"'")
	if run.exitCode == 0 || strings.Contains(run.stdout, "other-content") {
		t.Fatalf("non-granted read: exit %d, stdout %q, want a denied read", run.exitCode, run.stdout)
	}
}

func TestSandbox_WritesOnlyInScratchAndRemovesIt(t *testing.T) {
	b, _ := newTestSandbox(t)
	outside := t.TempDir()
	target := filepath.Join(outside, "x.txt")

	run := runSandboxed(t, b, stopOnError+"Set-Content '"+target+"' hi")
	if run.exitCode == 0 {
		t.Fatalf("write outside scratch exited 0, stdout %q", run.stdout)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("file outside scratch exists: stat err = %v", err)
	}

	run = runSandboxed(t, b, stopOnError+"Set-Content (Join-Path $env:RC_SANDBOX_SCRATCH_DIR 'x.txt') hi; Write-Output $env:RC_SANDBOX_SCRATCH_DIR")
	if run.exitCode != 0 {
		t.Fatalf("scratch write: exit %d, stderr %q", run.exitCode, run.stderr)
	}
	if got := strings.TrimSpace(run.stdout); !strings.EqualFold(got, run.scratchDir) {
		t.Fatalf("RC_SANDBOX_SCRATCH_DIR = %q, want the scratch dir %q", got, run.scratchDir)
	}
	if _, err := os.Stat(run.scratchDir); !os.IsNotExist(err) {
		t.Fatalf("scratch dir still exists after Wait: stat err = %v", err)
	}
}

func TestSandbox_ProfileStorageAndTempAreNotWritable(t *testing.T) {
	b, _ := newTestSandbox(t)
	run := runSandboxed(t, b, "Write-Output $env:TEMP")
	tempDir := strings.TrimSpace(run.stdout)
	if run.exitCode != 0 || !filepath.IsAbs(tempDir) {
		t.Fatalf("reading TEMP: exit %d, stdout %q, stderr %q", run.exitCode, run.stdout, run.stderr)
	}
	if _, err := os.Stat(tempDir); err != nil {
		t.Fatalf("the forced TEMP %q is not visible to the test process: %v", tempDir, err)
	}

	target := filepath.Join(tempDir, "rc-sandbox-test.txt")
	run = runSandboxed(t, b, stopOnError+"Set-Content '"+target+"' hi")
	if run.exitCode == 0 {
		t.Fatalf("write to the forced TEMP exited 0; the profile storage must not be writable")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("file %q exists after the denied write: stat err = %v", target, err)
	}

	run = runSandboxed(t, b, "Write-Output ok")
	if run.exitCode != 0 || run.stdout != "ok\r\n" || run.stderr != "" {
		t.Fatalf("plain command: exit %d, stdout %q, stderr %q; want exit 0, \"ok\\r\\n\" and no stderr (the readable TEMP keeps PowerShell quiet)", run.exitCode, run.stdout, run.stderr)
	}
}

func TestProbeCommand_UsesACoreCmdletOnlyForPowerShell(t *testing.T) {
	ps := NewAppContainerBackend([]string{`C:\Program Files\PowerShell\7\pwsh.exe`}, nil).(interface{ ProbeCommand() string })
	if got, want := ps.ProbeCommand(), "$ErrorActionPreference='Stop'; Write-Output ok | Out-Null; exit 0"; got != want {
		t.Fatalf("PowerShell probe = %q, want %q", got, want)
	}
	cmd := NewAppContainerBackend([]string{"cmd.exe", "/c"}, nil).(interface{ ProbeCommand() string })
	if got := cmd.ProbeCommand(); got != "exit 0" {
		t.Fatalf("cmd probe = %q, want %q", got, "exit 0")
	}
}

func TestSandboxEnv_CallerCannotOverrideTheScratchVariable(t *testing.T) {
	got := sandboxEnv(map[string]string{"rc_sandbox_scratch_dir": `C:\elsewhere`, "KEEP": "1"}, `C:\scratch`)
	want := map[string]string{scratchDirEnvVar: `C:\scratch`, "KEEP": "1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sandboxEnv = %v, want %v", got, want)
	}
}

func TestSandbox_RejectsNulInEnvironmentBeforeCreatingAnything(t *testing.T) {
	b, _ := newTestSandbox(t)
	h, err := b.Start(StartOptions{Command: "exit 0", Env: map[string]string{"BAD": "a\x00b"}})
	if h != nil || !errors.Is(err, ErrSandboxSetup) {
		t.Fatalf("Start = (%v, %v), want (nil, an ErrSandboxSetup error)", h, err)
	}
}

func TestSandbox_NativeRedirectToNulSucceeds(t *testing.T) {
	b, _ := newTestSandbox(t)
	run := runSandboxed(t, b, `cmd /c "echo x>NUL"; exit $LASTEXITCODE`)
	if run.exitCode != 0 {
		t.Fatalf("NUL redirect: exit %d, stdout %q, stderr %q", run.exitCode, run.stdout, run.stderr)
	}
}

func TestSandbox_BlocksLoopbackNetwork(t *testing.T) {
	b, _ := newTestSandbox(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { accepted.Add(1) })}
	go server.Serve(ln)
	defer server.Close()
	url := "http://127.0.0.1:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) + "/"

	// PowerShell runs in ConstrainedLanguage inside the container, which
	// rejects TcpClient on its own, so the connection is made by a native
	// program, with two controls proving that program works in both places.
	out, err := exec.Command("curl.exe", "-sS", "-m", "5", "-o", "NUL", url).CombinedOutput()
	if err != nil || accepted.Load() != 1 {
		t.Fatalf("unsandboxed control curl: err = %v, accepted = %d, output %q", err, accepted.Load(), out)
	}
	run := runSandboxed(t, b, "curl.exe --version; exit $LASTEXITCODE")
	if run.exitCode != 0 {
		t.Fatalf("curl does not run inside the container: exit %d, stderr %q", run.exitCode, run.stderr)
	}

	run = runSandboxed(t, b, "curl.exe -sS -m 5 -o NUL "+url+"; exit $LASTEXITCODE")
	if run.exitCode == 0 {
		t.Fatalf("sandboxed curl exited 0, stdout %q", run.stdout)
	}
	if accepted.Load() != 1 {
		t.Fatalf("listener accepted %d connections, want only the control one", accepted.Load())
	}
}

func TestSandbox_SetupFailureNeverRunsTheCommand(t *testing.T) {
	b, _ := newTestSandbox(t)
	marker := filepath.Join(t.TempDir(), "ran.txt")

	original := createProcessFn
	createProcessFn = func(*uint16, *uint16, *windows.SecurityAttributes, *windows.SecurityAttributes, bool, uint32, *uint16, *uint16, *windows.StartupInfo, *windows.ProcessInformation) error {
		return windows.ERROR_ACCESS_DENIED
	}
	defer func() { createProcessFn = original }()

	h, err := b.Start(StartOptions{Command: "Set-Content '" + marker + "' ran"})
	if h != nil {
		t.Fatalf("Start returned a handle despite the failure: %v", h)
	}
	if !errors.Is(err, ErrSandboxSetup) {
		t.Fatalf("Start error = %v, want it to wrap ErrSandboxSetup", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("command ran despite the setup failure: stat err = %v", statErr)
	}
}
