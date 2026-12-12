package agent

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestOpenLogFile_EmptyPathKeepsOutput(t *testing.T) {
	closer, err := OpenLogFile("")
	if err != nil {
		t.Fatalf("OpenLogFile: %v", err)
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestOpenLogFile_AppendsToFile(t *testing.T) {
	flags := log.Flags()
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		log.SetFlags(flags)
	})

	path := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(path, []byte("existing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closer, err := OpenLogFile(path)
	if err != nil {
		t.Fatalf("OpenLogFile: %v", err)
	}
	log.Print("new line")
	closer.Close()

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "existing\nnew line\n" {
		t.Fatalf("log file = %q", got)
	}
}

func TestOpenLogFile_RotatesOversizedFile(t *testing.T) {
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	path := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), maxLogFileBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".1", []byte("older generation"), 0o600); err != nil {
		t.Fatal(err)
	}

	closer, err := OpenLogFile(path)
	if err != nil {
		t.Fatalf("OpenLogFile: %v", err)
	}
	closer.Close()

	rotated, err := os.Stat(path + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Size() != maxLogFileBytes+1 {
		t.Fatalf("rotated size = %d, want %d", rotated.Size(), maxLogFileBytes+1)
	}
	current, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if current.Size() != 0 {
		t.Fatalf("current log size = %d, want 0", current.Size())
	}
}

func TestOpenLogFile_UnopenablePathReturnsError(t *testing.T) {
	if _, err := OpenLogFile(filepath.Join(t.TempDir(), "missing-dir", "agent.log")); err == nil {
		t.Fatal("expected an error for a path in a missing directory")
	}
}

// Windows opens files without FILE_SHARE_DELETE, so an open log cannot be
// renamed or deleted there; these tests need that to simulate rotation.
func skipIfOpenFileLocked(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be renamed or deleted on Windows")
	}
}

func newTestRotating(t *testing.T, interval time.Duration) (*rotatingFile, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.log")
	rf, err := openRotatingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rf.interval = interval
	t.Cleanup(func() { rf.Close() })
	return rf, path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRotatingFile_FollowsRename(t *testing.T) {
	skipIfOpenFileLocked(t)
	rf, path := newTestRotating(t, 0)
	rf.Write([]byte("before\n"))
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	rf.Write([]byte("after\n"))
	if got := readFile(t, path); got != "after\n" {
		t.Fatalf("new file = %q", got)
	}
	if got := readFile(t, path+".1"); got != "before\n" {
		t.Fatalf("rotated file = %q", got)
	}
}

func TestRotatingFile_RecreatesDeletedFile(t *testing.T) {
	skipIfOpenFileLocked(t)
	rf, path := newTestRotating(t, 0)
	rf.Write([]byte("before\n"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rf.Write([]byte("after\n"))
	if got := readFile(t, path); got != "after\n" {
		t.Fatalf("recreated file = %q", got)
	}
}

func TestRotatingFile_SameFileKeepsAppending(t *testing.T) {
	rf, path := newTestRotating(t, 0)
	rf.Write([]byte("a\n"))
	rf.Write([]byte("b\n"))
	if got := readFile(t, path); got != "a\nb\n" {
		t.Fatalf("file = %q", got)
	}
}

func TestRotatingFile_IntervalGatesCheck(t *testing.T) {
	skipIfOpenFileLocked(t)
	rf, path := newTestRotating(t, time.Hour)
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	rf.Write([]byte("early\n"))
	if got := readFile(t, path+".1"); got != "early\n" {
		t.Fatalf("rotated file = %q, want the write before the first check", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("path should not exist yet, stat err = %v", err)
	}
}

func TestRotatingFile_FailedReopenKeepsOldDescriptor(t *testing.T) {
	skipIfOpenFileLocked(t)
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent.log")
	rf, err := openRotatingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rf.interval = 0
	t.Cleanup(func() { rf.Close() })

	moved := dir + ".moved"
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if n, err := rf.Write([]byte("orphan\n")); err != nil || n != 7 {
		t.Fatalf("Write = %d, %v; want the old descriptor to take it", n, err)
	}
	if got := readFile(t, filepath.Join(moved, "agent.log")); got != "orphan\n" {
		t.Fatalf("old file = %q", got)
	}
	if err := os.Rename(moved, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	rf.Write([]byte("back\n"))
	if got := readFile(t, path); got != "back\n" {
		t.Fatalf("recovered file = %q", got)
	}
}

func TestRotatingFile_CloseIsIdempotentAndBlocksWrites(t *testing.T) {
	rf, path := newTestRotating(t, 0)
	if err := rf.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rf.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("Write after Close = %v, want os.ErrClosed", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Write after Close must not recreate the file, stat err = %v", err)
	}
}
