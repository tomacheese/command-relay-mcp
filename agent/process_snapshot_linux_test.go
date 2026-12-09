//go:build linux

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func writeFakeProc(t *testing.T, root, pid string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCollectLinuxProcessesFakeTree(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "uptime"), []byte("5000.00 100.00\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cpuinfo"), []byte("not a pid"), 0o644); err != nil {
		t.Fatal(err)
	}
	// starttime 100000 ticks = 1000 s after boot, so 4000 s elapsed.
	const stat = "42 (worker) S 1 42 42 0 -1 0 0 0 0 0 600 400 0 0 20 0 1 0 100000 0 0\n"
	writeFakeProc(t, root, "42", map[string]string{
		"stat": stat, "statm": "100 25 0 0 0 0 0\n", "cmdline": "/usr/bin/worker\x00--flag\x00",
	})
	const kthreadStat = "2 (kthreadd) S 0 0 0 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 0 0 0\n"
	writeFakeProc(t, root, "2", map[string]string{"stat": kthreadStat, "statm": "0 0 0 0 0 0 0\n", "cmdline": ""})
	// A PID directory that vanished: nothing inside.
	writeFakeProc(t, root, "99", nil)
	unreadable := filepath.Join(root, "77")
	writeFakeProc(t, root, "77", map[string]string{
		"stat": "77 (secret) S 1 77 77 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100000 0 0\n", "statm": "10 4 0 0 0 0 0\n", "cmdline": "x",
	})
	if os.Geteuid() != 0 {
		if err := os.Chmod(filepath.Join(unreadable, "cmdline"), 0); err != nil {
			t.Fatal(err)
		}
	}

	got, err := collectLinuxProcesses(context.Background(), root)
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	byPID := map[int]snapshotProcess{}
	for _, p := range got {
		byPID[p.PID] = p
	}
	if len(byPID) != 3 {
		t.Fatalf("pids = %v, want 2, 42 and 77 (99 vanished)", byPID)
	}

	worker := byPID[42]
	if worker.Name != "worker" || worker.PPID != 1 || worker.Command != "/usr/bin/worker --flag" || worker.Unreadable {
		t.Errorf("worker = %+v", worker)
	}
	if worker.CPUSeconds == nil || *worker.CPUSeconds != 10 {
		t.Errorf("worker cpu = %v, want 10 seconds", worker.CPUSeconds)
	}
	if worker.ElapsedSeconds == nil || *worker.ElapsedSeconds != 4000 {
		t.Errorf("worker elapsed = %v, want 4000", worker.ElapsedSeconds)
	}
	if want := 25 * uint64(os.Getpagesize()); worker.RSSBytes == nil || *worker.RSSBytes != want {
		t.Errorf("worker rss = %v, want %d", worker.RSSBytes, want)
	}
	if worker.User == "" {
		t.Error("worker user is empty")
	}

	kthread := byPID[2]
	if kthread.Name != "kthreadd" || kthread.Command != "" || kthread.Unreadable || kthread.RSSBytes != nil {
		t.Errorf("kernel thread = %+v, want name only, readable, no rss", kthread)
	}

	if os.Geteuid() != 0 {
		if p := byPID[77]; !p.Unreadable || p.Command != "" || p.Name != "secret" {
			t.Errorf("unreadable process = %+v, want listed with Unreadable and no command", p)
		}
	}
}

func TestCollectLinuxProcessesCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := collectLinuxProcesses(ctx, "/proc"); err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestCollectLinuxProcessesMissingRoot(t *testing.T) {
	if _, err := collectLinuxProcesses(context.Background(), filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("want an error for a missing /proc root")
	}
}

func TestCollectLinuxProcessesRealProc(t *testing.T) {
	marker := strconv.Itoa(200000 + os.Getpid())
	cmd := exec.Command("sleep", marker)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	got, err := collectLinuxProcesses(context.Background(), "/proc")
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	byPID := map[int]snapshotProcess{}
	for _, p := range got {
		byPID[p.PID] = p
	}
	child, ok := byPID[cmd.Process.Pid]
	if !ok {
		t.Fatalf("child pid %d not listed", cmd.Process.Pid)
	}
	if child.PPID != os.Getpid() || child.Name != "sleep" || child.Command != "sleep "+marker {
		t.Errorf("child = %+v", child)
	}
	if child.RSSBytes == nil || *child.RSSBytes == 0 || child.ElapsedSeconds == nil {
		t.Errorf("child rss/elapsed = %v/%v, want set", child.RSSBytes, child.ElapsedSeconds)
	}
	if _, ok := byPID[os.Getpid()]; !ok {
		t.Errorf("own pid %d not listed", os.Getpid())
	}
}
