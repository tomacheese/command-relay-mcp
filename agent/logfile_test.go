package agent

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"testing"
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
