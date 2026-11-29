//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"testing"

	"command-relay-mcp/internal/proto"
	"golang.org/x/sys/unix"
)

func runtimeHonorsPermissionBits() bool { return true }

func TestFileWriteTruncate_NewFileModeFollowsUmask(t *testing.T) {
	for _, tc := range []struct {
		umask int
		want  os.FileMode
	}{{0o022, 0o644}, {0o077, 0o600}} {
		old := unix.Umask(tc.umask)
		path := filepath.Join(t.TempDir(), "new.txt")
		rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("x")})
		unix.Umask(old)
		if rpcErr != nil {
			t.Fatalf("umask %04o: Write: %+v", tc.umask, rpcErr)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != tc.want {
			t.Fatalf("umask %04o: mode = %v, want %v", tc.umask, info.Mode().Perm(), tc.want)
		}
	}
}

func TestFileWriteTruncate_DevNullIsWrittenInPlace(t *testing.T) {
	if rpcErr := writeFileParams(t, FileWriteParams{Path: "/dev/null", ContentBase64: b64("discarded")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}
	info, err := os.Stat("/dev/null")
	if err != nil || info.Mode().IsRegular() {
		t.Fatalf("/dev/null must stay a device node: info=%v err=%v", info, err)
	}
}

func TestFileWriteTruncate_ChecksumIsVerifiedOnTheInPlacePathToo(t *testing.T) {
	wrong := sha256Hex("other")
	rpcErr := writeFileParams(t, FileWriteParams{Path: "/dev/null", ContentBase64: b64("x"), ExpectedSHA256: wrong})
	if rpcErr == nil || rpcErr.Code != proto.ErrChecksumMismatch {
		t.Fatalf("rpcErr = %+v, want %q", rpcErr, proto.ErrChecksumMismatch)
	}
}

func TestFileWriteTruncate_SymlinkToDevNullIsWrittenInPlace(t *testing.T) {
	link := filepath.Join(t.TempDir(), "null-link")
	if err := os.Symlink("/dev/null", link); err != nil {
		t.Fatal(err)
	}
	if rpcErr := writeFileParams(t, FileWriteParams{Path: link, ContentBase64: b64("discarded")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link must remain a symlink: info=%v err=%v", info, err)
	}
}

func TestFileWriteTruncate_ReadOnlyFileInWritableDirectoryIsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o444); err != nil {
		t.Fatal(err)
	}

	rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("new")})

	if rpcErr == nil || rpcErr.Code != proto.ErrPermissionDenied {
		t.Fatalf("rpcErr = %+v, want permission_denied", rpcErr)
	}
	if got := mustReadFile(t, path); got != "keep" {
		t.Fatalf("target content = %q, want it untouched", got)
	}
}

func TestFileWriteTruncate_ReadOnlyDirectoryIsPermissionDenied(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755)

	rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("new")})

	if rpcErr == nil || rpcErr.Code != proto.ErrPermissionDenied {
		t.Fatalf("rpcErr = %+v, want permission_denied", rpcErr)
	}
	wantPrefix := "cannot create a temporary file in directory " + dir + ": "
	if len(rpcErr.Message) < len(wantPrefix) || rpcErr.Message[:len(wantPrefix)] != wantPrefix {
		t.Fatalf("message = %q, want prefix %q", rpcErr.Message, wantPrefix)
	}
	if got := mustReadFile(t, path); got != "keep" {
		t.Fatalf("target content = %q, want it untouched", got)
	}
}
