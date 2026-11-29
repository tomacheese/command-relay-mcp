//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUpload_TempFileOfExistingTargetIsOwnerOnlyAndCommitKeepsTargetMode(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(dest, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	mustUpload(t, h, chunk(dest, "p", 0, "new", false))
	info, err := os.Stat(uploadTempPath(dest, "p"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("temp mode = %v, want 0600", info.Mode().Perm())
	}

	if err := os.Chmod(dest, 0o640); err != nil {
		t.Fatal(err)
	}
	mustUpload(t, h, chunk(dest, "p", 3, "", true))
	info, err = os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("destination mode = %v, want 0640", info.Mode().Perm())
	}
}

func TestUpload_CommitFollowsSymlinkedDestination(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	real := filepath.Join(dir, "real.txt")
	link := filepath.Join(dir, "link.txt")
	if err := os.WriteFile(real, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	mustUpload(t, h, chunk(link, "s", 0, "new", true))

	if target, err := os.Readlink(link); err != nil || target != real {
		t.Fatalf("link = %q, %v; want it to survive pointing at %s", target, err, real)
	}
	if got := readString(t, real); got != "new" {
		t.Fatalf("real file = %q, want new", got)
	}
}

func TestUpload_ReadOnlyTargetFailsOnFirstChunk(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "ro.txt")
	if err := os.WriteFile(dest, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	_, rpcErr := upload(t, h, chunk(dest, "ro", 0, "new", false))
	if rpcErr == nil || rpcErr.Code != "permission_denied" {
		t.Fatalf("error = %+v, want permission_denied", rpcErr)
	}
	if _, err := os.Lstat(uploadTempPath(dest, "ro")); !os.IsNotExist(err) {
		t.Fatalf("temp file created for a read-only target: %v", err)
	}
}

func TestUpload_SweepIgnoresSymlinks(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, ".v.upload-link")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(victim, old, old); err != nil {
		t.Fatal(err)
	}
	h.registerUploadTemp(link)

	mustUpload(t, h, state(filepath.Join(dir, "dest"), "trigger"))

	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("symlink was swept: %v", err)
	}
	if got := readString(t, victim); got != "keep" {
		t.Fatalf("victim = %q, want keep", got)
	}
}
