//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPackDirectory_SkipsAndCountsLinksAndSpecialFiles(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"real.txt": "r", "dir/inner.txt": "i"})
	if err := os.Symlink("real.txt", filepath.Join(src, "link-to-file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", filepath.Join(src, "link-to-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent", filepath.Join(src, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(src, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, res := mustPackAndExtract(t, src, packOptions{})
	want := []string{"dir/", "dir/inner.txt", "real.txt"}
	if tree := listTree(t, got); !equalStrings(tree, want) {
		t.Fatalf("tree = %v, want %v", tree, want)
	}
	if want := (packResult{Entries: 3, SkippedSymlinks: 3, SkippedOther: 1}); res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
}

func TestPackDirectory_DoesNotFollowAPathSwappedForALink(t *testing.T) {
	src := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTree(t, src, map[string]string{"f.txt": "plain"})
	target := filepath.Join(src, "f.txt")
	packBeforeOpen = func(path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, path); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { packBeforeOpen = func(string) {} }()

	staging, res := mustPackAndExtract(t, src, packOptions{})
	if tree := listTree(t, staging); len(tree) != 0 {
		t.Fatalf("tree = %v, want the swapped path skipped (%s)", tree, target)
	}
	if res != (packResult{SkippedOther: 1}) {
		t.Fatalf("result = %+v, want one skipped entry", res)
	}
}
