//go:build !windows

package agent

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// The error must name the file (as the Windows os.Open variant does) while
// still classifying through errors.Is and isMissingPath.
func TestOpenForReadErrorNamesPath(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone.txt")
	_, err := openForRead(missing)
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("error %q does not contain path %q", err, missing)
	}
	if !errors.Is(err, fs.ErrNotExist) || !isMissingPath(err) {
		t.Fatalf("error %q lost its not-exist classification", err)
	}
}
