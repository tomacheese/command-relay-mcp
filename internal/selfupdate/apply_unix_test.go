//go:build !windows

package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReplaceBinary(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "command-relay-agent")
	if err := os.WriteFile(dest, []byte("old contents"), 0o755); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	if err := replaceBinary(dest, []byte("new contents")); err != nil {
		t.Fatalf("replaceBinary: %v", err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "new contents" {
		t.Errorf("dest contents = %q, want %q", got, "new contents")
	}

	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("dest mode = %v, want executable", info.Mode())
	}

	// No leftover temp file in the same directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("dir entries = %v, want exactly the replaced binary", entries)
	}
}
