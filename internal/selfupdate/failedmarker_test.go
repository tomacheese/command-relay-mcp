package selfupdate

import (
	"path/filepath"
	"testing"
)

func TestFailedVersionMarker(t *testing.T) {
	target := filepath.Join(t.TempDir(), "agent.exe")

	if failedVersionBlocks(target, "v10.0.0") {
		t.Fatal("no marker yet: nothing should be blocked")
	}
	if err := markFailedVersion(target, "10.0.0"); err != nil {
		t.Fatal(err)
	}
	if !failedVersionBlocks(target, "v10.0.0") {
		t.Fatal("the marked release must be blocked, with or without the v prefix")
	}
	if !failedVersionBlocks(target, "10.0.0") {
		t.Fatal("the marked release must be blocked without the v prefix too")
	}
	if failedVersionBlocks(target, "v10.0.1") {
		t.Fatal("a newer release must not be blocked")
	}
	clearFailedVersion(target)
	if failedVersionBlocks(target, "v10.0.0") {
		t.Fatal("a cleared marker must not block")
	}
}
