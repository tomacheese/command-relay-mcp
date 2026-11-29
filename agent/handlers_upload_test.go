package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func upload(t *testing.T, h *FileHandlers, p FileUploadParams) (FileUploadResult, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	out, rpcErr := h.Upload(context.Background(), raw)
	if rpcErr != nil {
		return FileUploadResult{}, rpcErr
	}
	return out.(FileUploadResult), nil
}

func chunk(path, id string, offset int64, data string, commit bool) FileUploadParams {
	return FileUploadParams{Path: path, UploadID: id, Offset: &offset, ContentBase64: base64.StdEncoding.EncodeToString([]byte(data)), Commit: commit}
}

func state(path, id string) FileUploadParams { return FileUploadParams{Path: path, UploadID: id} }

func sumHex(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func mustUpload(t *testing.T, h *FileHandlers, p FileUploadParams) FileUploadResult {
	t.Helper()
	res, rpcErr := upload(t, h, p)
	if rpcErr != nil {
		t.Fatalf("Upload: %+v", rpcErr)
	}
	return res
}

func wantRPCError(t *testing.T, rpcErr *proto.RPCError, code, message string) {
	t.Helper()
	if rpcErr == nil {
		t.Fatalf("error = nil, want %s: %s", code, message)
	}
	if rpcErr.Code != code || rpcErr.Message != message {
		t.Fatalf("error = %s: %s, want %s: %s", rpcErr.Code, rpcErr.Message, code, message)
	}
}

func readString(t *testing.T, path string) string {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	return string(got)
}

func TestUpload_ChunksReachDestinationOnlyAtCommit(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.bin")
	const content = "aaaabbbbcc"

	r1 := mustUpload(t, h, chunk(dest, "u1", 0, content[:4], false))
	if r1.Received != 4 || r1.ChunkSHA256 != sumHex(content[:4]) || r1.Committed || r1.SHA256 != "" {
		t.Fatalf("first chunk result = %+v", r1)
	}
	r2 := mustUpload(t, h, chunk(dest, "u1", 4, content[4:8], false))
	if r2.Received != 8 {
		t.Fatalf("second chunk received = %d, want 8", r2.Received)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists before commit: %v", err)
	}

	r3 := mustUpload(t, h, FileUploadParams{Path: dest, UploadID: "u1", Offset: ptr(8), ContentBase64: base64.StdEncoding.EncodeToString([]byte(content[8:])), Commit: true, ExpectedSHA256: strings.ToUpper(sumHex(content))})
	if !r3.Committed || r3.Received != int64(len(content)) || r3.SHA256 != sumHex(content) {
		t.Fatalf("commit result = %+v", r3)
	}
	if got := readString(t, dest); got != content {
		t.Fatalf("destination = %q, want %q", got, content)
	}
	if _, err := os.Lstat(uploadTempPath(dest, "u1")); !os.IsNotExist(err) {
		t.Fatalf("temp file still exists after commit: %v", err)
	}
}

func ptr(v int64) *int64 { return &v }

func TestUpload_ResumesAfterRestartFromReportedOffset(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.bin")
	const content = "0123456789"

	mustUpload(t, &FileHandlers{}, chunk(dest, "resume", 0, content[:6], false))

	restarted := &FileHandlers{}
	st := mustUpload(t, restarted, state(dest, "resume"))
	if st.Received != 6 || st.SHA256 != sumHex(content[:6]) || st.ChunkSHA256 != sumHex("") || st.Committed {
		t.Fatalf("state = %+v, want received 6 with the digest of the first 6 bytes", st)
	}
	res := mustUpload(t, restarted, chunk(dest, "resume", st.Received, content[6:], true))
	if !res.Committed || readString(t, dest) != content {
		t.Fatalf("resumed upload: result %+v, destination %q", res, readString(t, dest))
	}
}

func TestUpload_StateQueryWithoutTempFileReportsZero(t *testing.T) {
	st := mustUpload(t, &FileHandlers{}, state(filepath.Join(t.TempDir(), "x"), "none"))
	if st.Received != 0 || st.SHA256 != sumHex("") {
		t.Fatalf("state = %+v, want received 0 and the empty-input digest", st)
	}
}

func TestUpload_RetriesAndGaps(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.bin")
	mustUpload(t, h, chunk(dest, "r", 0, "abcd", false))

	retry := mustUpload(t, h, chunk(dest, "r", 0, "abcd", false))
	if retry.Received != 4 {
		t.Fatalf("retry received = %d, want 4", retry.Received)
	}
	inner := mustUpload(t, h, chunk(dest, "r", 1, "bc", false))
	if inner.Received != 4 {
		t.Fatalf("inner retry received = %d, want 4", inner.Received)
	}

	_, rpcErr := upload(t, h, chunk(dest, "r", 0, "abXd", false))
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "offset_mismatch: upload has 4 bytes")
	_, rpcErr = upload(t, h, chunk(dest, "r", 2, "cdef", false))
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "offset_mismatch: upload has 4 bytes")
	_, rpcErr = upload(t, h, chunk(dest, "r", 6, "zz", false))
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "offset_mismatch: upload has 4 bytes")

	if got := readString(t, uploadTempPath(dest, "r")); got != "abcd" {
		t.Fatalf("temp content = %q, want abcd", got)
	}
}

func TestUpload_UnknownUploadAtNonZeroOffset(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.bin")
	_, rpcErr := upload(t, h, chunk(dest, "gone", 5, "", true))
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "unknown upload")
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination created by a commit without an upload: %v", err)
	}
}

func TestUpload_EmptyFileCommit(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "empty")
	res := mustUpload(t, h, chunk(dest, "e", 0, "", true))
	if !res.Committed || res.Received != 0 || res.SHA256 != sumHex("") {
		t.Fatalf("result = %+v", res)
	}
	if info, err := os.Stat(dest); err != nil || info.Size() != 0 {
		t.Fatalf("destination: %v, %v; want an empty file", info, err)
	}
}

func TestUpload_CommitChecksumMismatchKeepsDestination(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := chunk(dest, "c", 0, "new", true)
	p.ExpectedSHA256 = sumHex("something else")

	_, rpcErr := upload(t, h, p)
	wantRPCError(t, rpcErr, proto.ErrChecksumMismatch, "expected sha256 "+sumHex("something else")+", got "+sumHex("new"))
	if got := readString(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it unchanged", got)
	}
	if got := readString(t, uploadTempPath(dest, "c")); got != "new" {
		t.Fatalf("temp = %q, want it kept for inspection", got)
	}
}

func TestUpload_ReplacesExistingFile(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(dest, []byte("old content"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustUpload(t, h, chunk(dest, "x", 0, "new", false))
	if got := readString(t, dest); got != "old content" {
		t.Fatalf("destination before commit = %q, want the previous content", got)
	}
	mustUpload(t, h, chunk(dest, "x", 3, "", true))
	if got := readString(t, dest); got != "new" {
		t.Fatalf("destination after commit = %q, want new", got)
	}
}

func TestUpload_ChunkChecksumMismatchWritesNothing(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.bin")
	p := chunk(dest, "k", 0, "data", false)
	p.ExpectedChunkSHA256 = sumHex("other")
	_, rpcErr := upload(t, h, p)
	wantRPCError(t, rpcErr, proto.ErrChecksumMismatch, "expected sha256 "+sumHex("other")+", got "+sumHex("data"))
	if _, err := os.Lstat(uploadTempPath(dest, "k")); !os.IsNotExist(err) {
		t.Fatalf("temp file created for a rejected chunk: %v", err)
	}
}

func TestUpload_RejectsInvalidRequests(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	dest := filepath.Join(dir, "out.bin")
	good := base64.StdEncoding.EncodeToString([]byte("x"))
	tests := []struct {
		name    string
		p       FileUploadParams
		message string
	}{
		{"empty id", FileUploadParams{Path: dest, UploadID: "", Offset: ptr(0)}, "upload_id must match ^[A-Za-z0-9_-]{1,64}$"},
		{"long id", FileUploadParams{Path: dest, UploadID: strings.Repeat("a", 65), Offset: ptr(0)}, "upload_id must match ^[A-Za-z0-9_-]{1,64}$"},
		{"slash id", FileUploadParams{Path: dest, UploadID: "a/b", Offset: ptr(0)}, "upload_id must match ^[A-Za-z0-9_-]{1,64}$"},
		{"dotdot id", FileUploadParams{Path: dest, UploadID: "..", Offset: ptr(0)}, "upload_id must match ^[A-Za-z0-9_-]{1,64}$"},
		{"negative offset", FileUploadParams{Path: dest, UploadID: "n", Offset: ptr(-1)}, "offset must not be negative"},
		{"content without offset", FileUploadParams{Path: dest, UploadID: "n", ContentBase64: good}, "offset is required when content_base64, commit or an expected checksum is given"},
		{"commit without offset", FileUploadParams{Path: dest, UploadID: "n", Commit: true}, "offset is required when content_base64, commit or an expected checksum is given"},
		{"expected_sha256 without commit", FileUploadParams{Path: dest, UploadID: "n", Offset: ptr(0), ExpectedSHA256: sumHex("x")}, "expected_sha256 requires commit"},
		{"bad expected_sha256", FileUploadParams{Path: dest, UploadID: "n", Offset: ptr(0), Commit: true, ExpectedSHA256: "abc"}, "expected_sha256 must be 64 hex characters"},
		{"bad expected_chunk_sha256", FileUploadParams{Path: dest, UploadID: "n", Offset: ptr(0), ExpectedChunkSHA256: "zz"}, "expected_chunk_sha256 must be 64 hex characters"},
		{"directory destination", FileUploadParams{Path: dir, UploadID: "n", Offset: ptr(0)}, "upload destination " + dir + " must be a regular file or not exist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := upload(t, h, tc.p)
			wantRPCError(t, rpcErr, proto.ErrInvalidRequest, tc.message)
		})
	}
}

func TestUpload_RejectsOversizedChunk(t *testing.T) {
	h := &FileHandlers{}
	big := strings.Repeat("a", int(proto.MaxFileUploadChunkBytes)+1)
	_, rpcErr := upload(t, h, chunk(filepath.Join(t.TempDir(), "o"), "big", 0, big, false))
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "chunk of 2097153 bytes exceeds the 2097152 byte limit")
}

func TestUpload_SweepsOnlyIdleUploadTempFiles(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	old := time.Now().Add(-25 * time.Hour)
	young := time.Now().Add(-23 * time.Hour)
	files := map[string]time.Time{
		".a.upload-stale":    old,
		".b.upload-fresh":    young,
		"plain-old-file.txt": old,
		".c.tmp-0123":        old,
	}
	for name, mtime := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	mustUpload(t, h, state(filepath.Join(dir, "dest"), "trigger"))

	for name, wantKept := range map[string]bool{".a.upload-stale": false, ".b.upload-fresh": true, "plain-old-file.txt": true, ".c.tmp-0123": true} {
		_, err := os.Lstat(filepath.Join(dir, name))
		if kept := err == nil; kept != wantKept {
			t.Errorf("%s kept = %v, want %v", name, kept, wantKept)
		}
	}
}

func TestUpload_SweepSkipsTempFileInUse(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	stale := filepath.Join(dir, ".busy.upload-id")
	if err := os.WriteFile(stale, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	unlock := h.lockUpload(stale)
	h.sweepUploads(dir)
	unlock()
	if _, err := os.Lstat(stale); err != nil {
		t.Fatalf("a temp file in use was swept: %v", err)
	}
}

func TestUpload_FailedCommitRenameLeavesDestinationAndTemp(t *testing.T) {
	h := &FileHandlers{}
	dest := filepath.Join(t.TempDir(), "out.txt")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := renameFile
	renameFile = func(string, string) error { return os.ErrPermission }
	t.Cleanup(func() { renameFile = orig })

	_, rpcErr := upload(t, h, chunk(dest, "f", 0, "new", true))
	if rpcErr == nil || rpcErr.Code != proto.ErrPermissionDenied {
		t.Fatalf("error = %+v, want permission_denied", rpcErr)
	}
	if got := readString(t, dest); got != "old" {
		t.Fatalf("destination = %q, want it unchanged", got)
	}
}
