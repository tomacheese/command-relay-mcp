//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDirectoryDownload_CountsSkippedSymlinks(t *testing.T) {
	useArchiveTempDir(t)
	h := &FileHandlers{}
	src := tempRoot(t)
	writeTree(t, src, map[string]string{"real.txt": "r"})
	if err := os.Symlink("real.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	start := mustStartDir(t, h, src, 1<<30)
	if start.Entries != 1 || start.SkippedSymlinks != 1 || start.SkippedOther != 0 {
		t.Fatalf("start = %+v, want 1 entry and 1 skipped symlink", start)
	}
}

func TestDirectoryDownload_FollowsASymlinkedRootOnce(t *testing.T) {
	useArchiveTempDir(t)
	h := &FileHandlers{}
	real := tempRoot(t)
	writeTree(t, real, map[string]string{"a.txt": "alpha"})
	link := filepath.Join(t.TempDir(), "root-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	start := mustStartDir(t, h, link, 1<<30)
	if start.Entries != 1 {
		t.Fatalf("entries = %d, want 1 (a symlinked root must not produce an empty archive)", start.Entries)
	}
	staging := t.TempDir()
	if _, err := extractBytes(fetchDirArchive(t, h, link, start.DownloadID, ""), staging); err != nil {
		t.Fatal(err)
	}
	if tree := listTree(t, staging); !equalStrings(tree, []string{"a.txt"}) {
		t.Fatalf("tree = %v", tree)
	}
}
