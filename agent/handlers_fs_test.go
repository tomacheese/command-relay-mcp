package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestFileWriteThenRead_RoundTrips(t *testing.T) {
	h := &FileHandlers{}
	path := filepath.Join(t.TempDir(), "a.txt")

	writeParams, _ := json.Marshal(FileWriteParams{Path: path, ContentBase64: base64.StdEncoding.EncodeToString([]byte("hello"))})
	if _, rpcErr := h.Write(context.Background(), writeParams); rpcErr != nil {
		t.Fatalf("Write: %+v", rpcErr)
	}

	readParams, _ := json.Marshal(FileReadParams{Path: path})
	result, rpcErr := h.Read(context.Background(), readParams)
	if rpcErr != nil {
		t.Fatalf("Read: %+v", rpcErr)
	}
	res := result.(FileReadResult)
	got, err := base64.StdEncoding.DecodeString(res.ContentBase64)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("content = %q, want hello", got)
	}
}

func TestFileWriteAppendMode_AppendsRatherThanTruncates(t *testing.T) {
	h := &FileHandlers{}
	path := filepath.Join(t.TempDir(), "a.txt")

	for _, chunk := range []string{"ab", "cd"} {
		params, _ := json.Marshal(FileWriteParams{Path: path, ContentBase64: base64.StdEncoding.EncodeToString([]byte(chunk)), Mode: "append"})
		if _, rpcErr := h.Write(context.Background(), params); rpcErr != nil {
			t.Fatalf("Write: %+v", rpcErr)
		}
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "abcd" {
		t.Fatalf("content = %q, want abcd", got)
	}
}

func TestFileStat_ReportsSizeAndIsDir(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	params, _ := json.Marshal(FileStatParams{Path: file})
	result, rpcErr := h.Stat(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("Stat: %+v", rpcErr)
	}
	res := result.(FileStatResult)
	if res.Size != 5 || res.IsDir {
		t.Fatalf("res = %+v", res)
	}
}

func TestFileList_ListsDirectoryEntries(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}

	params, _ := json.Marshal(FileListParams{Path: dir})
	result, rpcErr := h.List(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("List: %+v", rpcErr)
	}
	res := result.(FileListResult)
	if len(res.Entries) != 2 {
		t.Fatalf("entries = %+v", res.Entries)
	}
}

func TestFileMove_RenamesFile(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	from := filepath.Join(dir, "a.txt")
	to := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(from, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	params, _ := json.Marshal(FileMoveParams{From: from, To: to})
	if _, rpcErr := h.Move(context.Background(), params); rpcErr != nil {
		t.Fatalf("Move: %+v", rpcErr)
	}
	if _, err := os.Stat(to); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}
	if _, err := os.Stat(from); !os.IsNotExist(err) {
		t.Fatalf("original file still present: %v", err)
	}
}

func TestFileDelete_RemovesFile(t *testing.T) {
	h := &FileHandlers{}
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	params, _ := json.Marshal(FileDeleteParams{Path: path})
	if _, rpcErr := h.Delete(context.Background(), params); rpcErr != nil {
		t.Fatalf("Delete: %+v", rpcErr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still present: %v", err)
	}
}

func TestDirectoryCreate_NonRecursiveFailsOnMissingParent(t *testing.T) {
	h := &FileHandlers{}
	dir := filepath.Join(t.TempDir(), "missing-parent", "child")

	params, _ := json.Marshal(DirectoryCreateParams{Path: dir})
	_, rpcErr := h.CreateDirectory(context.Background(), params)
	if rpcErr == nil {
		t.Fatal("expected an error for a missing parent without recursive:true")
	}
}

func TestDirectoryCreate_RecursiveCreatesParents(t *testing.T) {
	h := &FileHandlers{}
	dir := filepath.Join(t.TempDir(), "missing-parent", "child")

	params, _ := json.Marshal(DirectoryCreateParams{Path: dir, Recursive: true})
	if _, rpcErr := h.CreateDirectory(context.Background(), params); rpcErr != nil {
		t.Fatalf("CreateDirectory: %+v", rpcErr)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("directory not created: err=%v", err)
	}
}

func TestFileRead_RejectsEmptyPath(t *testing.T) {
	h := &FileHandlers{}
	params, _ := json.Marshal(FileReadParams{Path: ""})
	_, rpcErr := h.Read(context.Background(), params)
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
		t.Fatalf("rpcErr = %+v, want invalid_request", rpcErr)
	}
}

func TestFileWrite_RejectsUnknownMode(t *testing.T) {
	h := &FileHandlers{}
	path := filepath.Join(t.TempDir(), "a.txt")

	params, _ := json.Marshal(FileWriteParams{Path: path, ContentBase64: base64.StdEncoding.EncodeToString([]byte("x")), Mode: "trunc"})
	_, rpcErr := h.Write(context.Background(), params)
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
		t.Fatalf("rpcErr = %+v, want invalid_request", rpcErr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file should not have been created for a rejected mode: err=%v", err)
	}
}

// TestFileRead_RejectsOversizedFileWithoutLoadingIt verifies that
// file.read rejects a file larger than proto.MaxFileReadBytes with
// ErrFileTooLarge, via a size check rather than loading the file into
// memory first.
func TestFileRead_RejectsOversizedFileWithoutLoadingIt(t *testing.T) {
	h := &FileHandlers{}
	path := filepath.Join(t.TempDir(), "big.bin")

	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// Sparse file: Truncate sets the logical size without allocating
	// (or loading) proto.MaxFileReadBytes+1 bytes of real data, so this
	// test stays fast and light on memory regardless of the outcome
	// being verified.
	if err := f.Truncate(proto.MaxFileReadBytes + 1); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	readParams, _ := json.Marshal(FileReadParams{Path: path})
	_, rpcErr := h.Read(context.Background(), readParams)
	if rpcErr == nil {
		t.Fatal("Read: want an error for an oversized file, got nil")
	}
	if rpcErr.Code != proto.ErrFileTooLarge {
		t.Fatalf("rpcErr.Code = %q, want %q", rpcErr.Code, proto.ErrFileTooLarge)
	}
}

func TestFileRead_EnforcesLimitOnOpenedFileAfterGrowth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "growing.bin")
	if err := os.WriteFile(path, []byte("initial"), 0o600); err != nil {
		t.Fatal(err)
	}

	opened, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	initialInfo, err := opened.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if initialInfo.Size() > proto.MaxFileReadBytes {
		t.Fatalf("initial size = %d, want at most %d", initialInfo.Size(), proto.MaxFileReadBytes)
	}

	appender, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := appender.Truncate(proto.MaxFileReadBytes + 1); err != nil {
		appender.Close()
		t.Fatal(err)
	}
	if err := appender.Close(); err != nil {
		t.Fatal(err)
	}

	_, _, rpcErr := readOpenedFile(opened, 0, nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrFileTooLarge {
		t.Fatalf("readOpenedFile error = %+v, want %q", rpcErr, proto.ErrFileTooLarge)
	}
}

// countingReaderAt serves size zero bytes and records how many it handed out.
type countingReaderAt struct {
	size int64
	read int64
}

func (c *countingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= c.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	if off+n > c.size {
		n = c.size - off
	}
	c.read += n
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

func int64Ptr(v int64) *int64 { return &v }

func TestReadRange_ReadsOnlyTheRequestedTail(t *testing.T) {
	const size = 5 << 20
	const tail = 25 << 10
	src := &countingReaderAt{size: size}

	data, rpcErr := readRange(src, size, size-tail, int64Ptr(tail))
	if rpcErr != nil {
		t.Fatalf("readRange: %+v", rpcErr)
	}
	if len(data) != tail || src.read != tail {
		t.Fatalf("returned %d bytes, source served %d bytes, want %d for both", len(data), src.read, tail)
	}
}

func TestReadRange_RejectsInvalidArguments(t *testing.T) {
	cases := []struct {
		name     string
		size     int64
		offset   int64
		maxBytes *int64
		wantCode string
		wantMsg  string
	}{
		{"negative offset", 10, -1, nil, proto.ErrInvalidRequest, "offset must not be negative"},
		{"zero max_bytes", 10, 0, int64Ptr(0), proto.ErrInvalidRequest, "max_bytes must be between 1 and 8388608"},
		{"negative max_bytes", 10, 0, int64Ptr(-5), proto.ErrInvalidRequest, "max_bytes must be between 1 and 8388608"},
		{"max_bytes above limit", 10, 0, int64Ptr(proto.MaxFileReadBytes + 1), proto.ErrInvalidRequest, "max_bytes must be between 1 and 8388608"},
		{"offset past end", 10, 11, nil, proto.ErrInvalidRequest, "offset 11 exceeds file size 10"},
		{"remaining above limit without max_bytes", proto.MaxFileReadBytes + 10, 5, nil, proto.ErrFileTooLarge, "8388613 bytes from offset 5 exceed the 8388608 byte limit; pass max_bytes to read a range"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := readRange(&countingReaderAt{size: tc.size}, tc.size, tc.offset, tc.maxBytes)
			if rpcErr == nil {
				t.Fatal("readRange: want an error, got nil")
			}
			if rpcErr.Code != tc.wantCode || rpcErr.Message != tc.wantMsg {
				t.Fatalf("rpcErr = {%q, %q}, want {%q, %q}", rpcErr.Code, rpcErr.Message, tc.wantCode, tc.wantMsg)
			}
		})
	}
}

func TestReadRange_OffsetAtEndReturnsEmpty(t *testing.T) {
	data, rpcErr := readRange(&countingReaderAt{size: 10}, 10, 10, nil)
	if rpcErr != nil || len(data) != 0 {
		t.Fatalf("data=%d bytes rpcErr=%+v, want empty and no error", len(data), rpcErr)
	}
}

func TestReadRange_LargeFileWithMaxBytesSucceeds(t *testing.T) {
	size := proto.MaxFileReadBytes + 10
	data, rpcErr := readRange(&countingReaderAt{size: size}, size, 0, int64Ptr(1024))
	if rpcErr != nil || len(data) != 1024 {
		t.Fatalf("data=%d bytes rpcErr=%+v, want 1024 bytes", len(data), rpcErr)
	}
}

func TestFileRead_PagesThroughFileByteForByte(t *testing.T) {
	h := &FileHandlers{}
	content := make([]byte, 1024)
	for i := range content {
		content[i] = byte(i % 251)
	}
	path := filepath.Join(t.TempDir(), "paged.bin")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}

	var got []byte
	offset := int64(0)
	pages := 0
	for {
		params, _ := json.Marshal(FileReadParams{Path: path, Offset: int64Ptr(offset), MaxBytes: int64Ptr(100)})
		result, rpcErr := h.Read(context.Background(), params)
		if rpcErr != nil {
			t.Fatalf("Read at offset %d: %+v", offset, rpcErr)
		}
		res := result.(FileReadResult)
		if res.Size != 1024 || res.Offset != offset {
			t.Fatalf("Size=%d Offset=%d, want 1024 and %d", res.Size, res.Offset, offset)
		}
		chunk, err := base64.StdEncoding.DecodeString(res.ContentBase64)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, chunk...)
		offset += int64(len(chunk))
		pages++
		if !res.HasMore {
			break
		}
		if pages > 20 {
			t.Fatal("paging did not terminate")
		}
	}
	if pages != 11 || string(got) != string(content) {
		t.Fatalf("pages=%d identical=%v, want 11 pages and identical content", pages, string(got) == string(content))
	}
}

func TestFileRead_WholeFileReportsSizeOffsetAndNoMore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	params, _ := json.Marshal(FileReadParams{Path: path})
	result, rpcErr := (&FileHandlers{}).Read(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("Read: %+v", rpcErr)
	}
	res := result.(FileReadResult)
	if res.Size != 5 || res.Offset != 0 || res.HasMore {
		t.Fatalf("result = %+v, want Size=5 Offset=0 HasMore=false", res)
	}
	encoded, _ := json.Marshal(res)
	if string(encoded) != `{"content_base64":"aGVsbG8=","size":5,"offset":0,"has_more":false,"chunk_sha256":"`+sumHex("hello")+`"}` {
		t.Fatalf("encoded = %s", encoded)
	}
}

func TestFileRead_AcceptsFileAtLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limit.bin")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(proto.MaxFileReadBytes); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	params, _ := json.Marshal(FileReadParams{Path: path})
	result, rpcErr := (&FileHandlers{}).Read(context.Background(), params)
	if rpcErr != nil {
		t.Fatalf("Read: %+v", rpcErr)
	}
	if got := result.(FileReadResult).Size; got != proto.MaxFileReadBytes {
		t.Fatalf("Read size = %d, want %d", got, proto.MaxFileReadBytes)
	}
}
