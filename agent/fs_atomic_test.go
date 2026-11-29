package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

func writeFileParams(t *testing.T, params FileWriteParams) *proto.RPCError {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	_, rpcErr := (&FileHandlers{}).Write(context.Background(), raw)
	return rpcErr
}

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestFileWriteTruncate_ReplacesContentKeepsModeAndLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("old content that is longer"), 0o600); err != nil {
		t.Fatal(err)
	}

	if rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("new")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}

	if got := mustReadFile(t, path); got != "new" {
		t.Fatalf("content = %q, want new", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtimeHonorsPermissionBits() && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	if got := dirNames(t, dir); !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("directory entries = %v, want only a.txt", got)
	}
}

func TestFileWriteTruncate_CreatesMissingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new.txt")

	if rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("hello")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}
	if got := mustReadFile(t, path); got != "hello" {
		t.Fatalf("content = %q, want hello", got)
	}
	if got := dirNames(t, dir); !reflect.DeepEqual(got, []string{"new.txt"}) {
		t.Fatalf("directory entries = %v, want only new.txt", got)
	}
}

func TestFileWriteTruncate_WritesThroughSymlinkAndKeepsTheLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	link := filepath.Join(dir, "link.txt")
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if rpcErr := writeFileParams(t, FileWriteParams{Path: link, ContentBase64: b64("new")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}

	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link was replaced by a %v", info.Mode())
	}
	if got := mustReadFile(t, target); got != "new" {
		t.Fatalf("target content = %q, want new", got)
	}
}

func TestFileWriteTruncate_DanglingSymlinkCreatesItsTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "missing.txt")
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if rpcErr := writeFileParams(t, FileWriteParams{Path: link, ContentBase64: b64("made")}); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}

	if got := mustReadFile(t, target); got != "made" {
		t.Fatalf("target content = %q, want made", got)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link must remain a symlink: info=%v err=%v", info, err)
	}
}

func TestFileWriteTruncate_ExpectedSHA256MatchSucceedsCaseInsensitively(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	digest := sha256Hex("payload")

	for _, expected := range []string{digest, upper(digest)} {
		if rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("payload"), ExpectedSHA256: expected}); rpcErr != nil {
			t.Fatalf("Write with expected_sha256 %s: %+v", expected, rpcErr)
		}
	}
	if got := mustReadFile(t, path); got != "payload" {
		t.Fatalf("content = %q, want payload", got)
	}
}

func upper(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c >= 'a' && c <= 'f' {
			out[i] = c - 'a' + 'A'
		}
	}
	return string(out)
}

func TestFileWriteTruncate_ChecksumMismatchLeavesTargetUntouched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	wrong := sha256Hex("something else")

	rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("payload"), ExpectedSHA256: wrong})

	if rpcErr == nil || rpcErr.Code != proto.ErrChecksumMismatch {
		t.Fatalf("rpcErr = %+v, want %q", rpcErr, proto.ErrChecksumMismatch)
	}
	wantMsg := "expected sha256 " + wrong + ", got " + sha256Hex("payload")
	if rpcErr.Message != wantMsg {
		t.Fatalf("message = %q, want %q", rpcErr.Message, wantMsg)
	}
	if got := mustReadFile(t, path); got != "keep me" {
		t.Fatalf("target content = %q, want it untouched", got)
	}
	if got := dirNames(t, dir); !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("directory entries = %v, want only a.txt", got)
	}
}

func TestFileWriteTruncate_RenameFailureLeavesTargetIntactAndNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	original := renameFile
	renameFile = func(string, string) error { return errors.New("injected rename failure") }
	defer func() { renameFile = original }()

	rpcErr := writeFileParams(t, FileWriteParams{Path: path, ContentBase64: b64("payload")})

	if rpcErr == nil || rpcErr.Code != proto.ErrInternal || rpcErr.Message != "injected rename failure" {
		t.Fatalf("rpcErr = %+v, want internal_error with the rename error", rpcErr)
	}
	if got := mustReadFile(t, path); got != "keep me" {
		t.Fatalf("target content = %q, want it untouched", got)
	}
	if got := dirNames(t, dir); !reflect.DeepEqual(got, []string{"a.txt"}) {
		t.Fatalf("directory entries = %v, want only a.txt", got)
	}
}

func TestFileWrite_RejectsInvalidExpectedSHA256BeforeTouchingTheFileSystem(t *testing.T) {
	cases := []struct {
		name    string
		params  FileWriteParams
		wantMsg string
	}{
		{"not hex", FileWriteParams{ExpectedSHA256: "zz"}, "expected_sha256 must be 64 hex characters"},
		{"wrong length", FileWriteParams{ExpectedSHA256: sha256Hex("x")[:63]}, "expected_sha256 must be 64 hex characters"},
		{"append mode", FileWriteParams{Mode: "append", ExpectedSHA256: sha256Hex("x")}, "expected_sha256 is not supported with mode append"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "a.txt")
			tc.params.Path = path
			tc.params.ContentBase64 = b64("x")

			rpcErr := writeFileParams(t, tc.params)

			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.wantMsg {
				t.Fatalf("rpcErr = %+v, want invalid_request %q", rpcErr, tc.wantMsg)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("file must not exist after a rejected request: err=%v", err)
			}
		})
	}
}
