package agent

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"command-relay-mcp/internal/proto"
)

func archiveUploadCtx(ctx context.Context, t *testing.T, h *FileHandlers, p ArchiveUploadParams) (ArchiveUploadResult, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	out, rpcErr := h.ArchiveUpload(ctx, raw)
	if rpcErr != nil {
		return ArchiveUploadResult{}, rpcErr
	}
	return out.(ArchiveUploadResult), nil
}

func archiveChunk(dest, id string, offset int64, data []byte, commit bool) ArchiveUploadParams {
	return ArchiveUploadParams{Destination: dest, UploadID: id, Offset: &offset, ContentBase64: base64.StdEncoding.EncodeToString(data), Commit: commit}
}

// uploadWholeArchive sends data as one chunk with commit.
func uploadWholeArchive(t *testing.T, h *FileHandlers, dest, id string, data []byte) (ArchiveUploadResult, *proto.RPCError) {
	t.Helper()
	p := archiveChunk(dest, id, 0, data, true)
	p.ExpectedSHA256 = digestHex(data)
	return archiveUploadCtx(context.Background(), t, h, p)
}

func TestArchiveUpload_ExtractsAChunkedUpload(t *testing.T) {
	h := &FileHandlers{}
	parent := t.TempDir()
	dest := filepath.Join(parent, "tool")
	data := buildTarGz(t,
		fileEntry("bin/run.sh", "#!/bin/sh\n", 0o755),
		fileEntry("README", "readme", 0o644),
		dirEntry("empty/"),
	)
	half := int64(len(data) / 2)

	first, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, "up1", 0, data[:half], false))
	if rpcErr != nil || first.Committed || first.Received != half || first.Extracted != nil {
		t.Fatalf("first chunk = %+v, %+v", first, rpcErr)
	}
	if got := dirNames(t, parent); !equalStrings(got, []string{".tool.upload-up1"}) {
		t.Fatalf("parent while uploading = %v, want only the temp archive", got)
	}
	last := archiveChunk(dest, "up1", half, data[half:], true)
	last.ExpectedSHA256 = digestHex(data)
	res, rpcErr := archiveUploadCtx(context.Background(), t, h, last)
	if rpcErr != nil {
		t.Fatalf("commit: %+v", rpcErr)
	}
	if !res.Committed || res.SHA256 != digestHex(data) || res.Extracted == nil || *res.Extracted != (extractSummary{Files: 2, Directories: 1, Bytes: 16}) {
		t.Fatalf("commit result = %+v extracted=%+v", res, res.Extracted)
	}
	if got := dirNames(t, parent); !equalStrings(got, []string{"tool"}) {
		t.Fatalf("parent after commit = %v, want only the destination", got)
	}
	if tree := listTree(t, dest); !equalStrings(tree, []string{"README", "bin/", "bin/run.sh", "empty/"}) {
		t.Fatalf("tree = %v", tree)
	}
	if got := readString(t, filepath.Join(dest, "README")); got != "readme" {
		t.Fatalf("README = %q", got)
	}
}

func TestArchiveUpload_EmptyArchiveCreatesAnEmptyDirectory(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "out")
	res, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "e1", buildTarGz(t))
	if rpcErr != nil || !res.Committed || *res.Extracted != (extractSummary{}) {
		t.Fatalf("result = %+v, %+v", res, rpcErr)
	}
	if info, err := os.Stat(dest); err != nil || !info.IsDir() || len(dirNames(t, dest)) != 0 {
		t.Fatalf("destination = %v, %v; want an empty directory", info, err)
	}
}

func TestArchiveUpload_RejectedArchivesWriteNothing(t *testing.T) {
	good := fileEntry("ok.txt", "fine", 0o644)
	tests := []struct {
		name    string
		entries []testEntry
		wantErr string
	}{
		{"dot-dot", []testEntry{fileEntry("../evil", "x", 0o644)}, `entry name "../evil" contains a .. element`},
		{"nested dot-dot", []testEntry{fileEntry("a/../../evil", "x", 0o644)}, `entry name "a/../../evil" contains a .. element`},
		{"absolute", []testEntry{fileEntry("/abs/evil", "x", 0o644)}, `entry name "/abs/evil" is absolute`},
		{"windows drive", []testEntry{fileEntry(`C:\evil`, "x", 0o644)}, `entry name "C:\\evil" contains a backslash`},
		{"valid entries then a traversal", []testEntry{good, fileEntry("../evil", "x", 0o644)}, `entry name "../evil" contains a .. element`},
		{"symlink", []testEntry{good, {hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"}}}, `entry "link" has unsupported type "2"; only regular files and directories are extracted`},
		{"hard link", []testEntry{good, {hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "ok.txt"}}}, `entry "hard" has unsupported type "1"; only regular files and directories are extracted`},
		{"device", []testEntry{good, {hdr: tar.Header{Name: "dev", Typeflag: tar.TypeChar}}}, `entry "dev" has unsupported type "3"; only regular files and directories are extracted`},
		{"fifo", []testEntry{good, {hdr: tar.Header{Name: "pipe", Typeflag: tar.TypeFifo}}}, `entry "pipe" has unsupported type "6"; only regular files and directories are extracted`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grand := t.TempDir()
			parent := filepath.Join(grand, "parent")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			dest := filepath.Join(parent, "dest")
			_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "bad1", buildTarGz(t, tt.entries...))
			wantRPCError(t, rpcErr, proto.ErrInvalidRequest, tt.wantErr)
			if got := dirNames(t, parent); len(got) != 0 {
				t.Fatalf("parent after a rejected archive = %v, want it unchanged (empty)", got)
			}
			if got := dirNames(t, grand); !equalStrings(got, []string{"parent"}) {
				t.Fatalf("grandparent = %v, want only the parent", got)
			}
		})
	}
}

func TestArchiveUpload_DamagedAndOversizedArchivesAreConsumed(t *testing.T) {
	t.Run("not gzip", func(t *testing.T) {
		parent := t.TempDir()
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, filepath.Join(parent, "dest"), "g1", []byte("plain text"))
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive is not gzip-compressed: gzip: invalid header")
		if got := dirNames(t, parent); len(got) != 0 {
			t.Fatalf("parent = %v, want it unchanged", got)
		}
	})
	t.Run("entry limit", func(t *testing.T) {
		defer func(old int) { maxExtractEntries = old }(maxExtractEntries)
		maxExtractEntries = 1
		parent := t.TempDir()
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, filepath.Join(parent, "dest"), "b1", buildTarGz(t, dirEntry("a/"), dirEntry("b/")))
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive has more than 1 entries")
		if got := dirNames(t, parent); len(got) != 0 {
			t.Fatalf("parent = %v, want it unchanged", got)
		}
	})
	t.Run("file byte limit", func(t *testing.T) {
		defer func(old int64) { maxExtractFileBytes = old }(maxExtractFileBytes)
		maxExtractFileBytes = 3
		parent := t.TempDir()
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, filepath.Join(parent, "dest"), "b2", buildTarGz(t, fileEntry("big", "12345", 0o644)))
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, `entry "big" would exceed the 3 byte extraction limit`)
		if got := dirNames(t, parent); len(got) != 0 {
			t.Fatalf("parent = %v, want it unchanged", got)
		}
	})
}

func TestArchiveUpload_DestinationRules(t *testing.T) {
	data := buildTarGz(t, fileEntry("a.txt", "alpha", 0o644))

	t.Run("non-empty directory", func(t *testing.T) {
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		writeTree(t, dest, map[string]string{"old.txt": "old"})
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "d1", data)
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive destination "+dest+" is not empty")
		if got := dirNames(t, parent); !equalStrings(got, []string{"dest"}) {
			t.Fatalf("parent = %v, want only dest", got)
		}
		if got := readString(t, filepath.Join(dest, "old.txt")); got != "old" {
			t.Fatalf("old.txt = %q, want it untouched", got)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		parent := t.TempDir()
		dest := writeTemp(t, parent, "dest", "file")
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "d2", data)
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive destination "+dest+" must be absent or an empty directory")
		if got := readString(t, dest); got != "file" {
			t.Fatalf("destination file = %q, want it untouched", got)
		}
	})
	t.Run("missing parent", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "no-such-dir", "dest")
		_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "d3", data)
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
			t.Fatalf("error = %+v, want invalid_request", rpcErr)
		}
	})
	t.Run("empty directory is replaced", func(t *testing.T) {
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		if err := os.Mkdir(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		res, rpcErr := uploadWholeArchive(t, &FileHandlers{}, dest, "d4", data)
		if rpcErr != nil || !res.Committed {
			t.Fatalf("result = %+v, %+v", res, rpcErr)
		}
		if got := readString(t, filepath.Join(dest, "a.txt")); got != "alpha" {
			t.Fatalf("a.txt = %q", got)
		}
		if got := dirNames(t, parent); !equalStrings(got, []string{"dest"}) {
			t.Fatalf("parent = %v", got)
		}
	})
	t.Run("destination appears during upload", func(t *testing.T) {
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		h := &FileHandlers{}
		if _, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, "d5", 0, data, false)); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		writeTree(t, dest, map[string]string{"squatter": "x"})
		_, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, "d5", int64(len(data)), nil, true))
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive destination "+dest+" is not empty")
		if got := dirNames(t, dest); !equalStrings(got, []string{"squatter"}) {
			t.Fatalf("destination = %v, want it untouched", got)
		}
	})
}

func TestArchiveUpload_ChecksumMismatchKeepsTheUploadForARetry(t *testing.T) {
	h := &FileHandlers{}
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	data := buildTarGz(t, fileEntry("a.txt", "alpha", 0o644))

	bad := archiveChunk(dest, "c1", 0, data, true)
	bad.ExpectedSHA256 = digestHex([]byte("something else"))
	_, rpcErr := archiveUploadCtx(context.Background(), t, h, bad)
	if rpcErr == nil || rpcErr.Code != proto.ErrChecksumMismatch {
		t.Fatalf("error = %+v, want checksum_mismatch", rpcErr)
	}
	if got := dirNames(t, parent); !equalStrings(got, []string{".dest.upload-c1"}) {
		t.Fatalf("parent = %v, want only the kept temp archive", got)
	}

	retry := archiveChunk(dest, "c1", int64(len(data)), nil, true)
	retry.ExpectedSHA256 = digestHex(data)
	res, rpcErr := archiveUploadCtx(context.Background(), t, h, retry)
	if rpcErr != nil || !res.Committed {
		t.Fatalf("retry = %+v, %+v", res, rpcErr)
	}
	if got := dirNames(t, parent); !equalStrings(got, []string{"dest"}) {
		t.Fatalf("parent after the retry = %v", got)
	}
}

func TestArchiveUpload_CanceledCommitKeepsTheUploadAndRemovesStaging(t *testing.T) {
	h := &FileHandlers{}
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	data := buildTarGz(t, fileEntry("a.txt", "alpha", 0o644))
	if _, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, "k1", 0, data, false)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, rpcErr := archiveUploadCtx(ctx, t, h, archiveChunk(dest, "k1", int64(len(data)), nil, true))
	wantRPCError(t, rpcErr, proto.ErrTimeout, "archive extraction was canceled")
	if got := dirNames(t, parent); !equalStrings(got, []string{".dest.upload-k1"}) {
		t.Fatalf("parent = %v, want only the kept temp archive", got)
	}
	res, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, "k1", int64(len(data)), nil, true))
	if rpcErr != nil || !res.Committed {
		t.Fatalf("retry = %+v, %+v", res, rpcErr)
	}
}

func TestArchiveUpload_RenameFailureLeavesNothingBehind(t *testing.T) {
	original := renameFile
	renameFile = func(string, string) error { return errors.New("injected rename failure") }
	defer func() { renameFile = original }()

	parent := t.TempDir()
	_, rpcErr := uploadWholeArchive(t, &FileHandlers{}, filepath.Join(parent, "dest"), "r1", buildTarGz(t, fileEntry("a.txt", "alpha", 0o644)))
	wantRPCError(t, rpcErr, proto.ErrInternal, "injected rename failure")
	if got := dirNames(t, parent); len(got) != 0 {
		t.Fatalf("parent = %v, want no staging directory and no temp archive", got)
	}
}

func TestArchiveUpload_ARepeatedCommitNeverExtractsTwice(t *testing.T) {
	t.Run("sequential", func(t *testing.T) {
		h := &FileHandlers{}
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		data := buildTarGz(t, fileEntry("a.txt", "alpha", 0o644))
		if _, rpcErr := uploadWholeArchive(t, h, dest, "s1", data); rpcErr != nil {
			t.Fatal(rpcErr)
		}
		_, rpcErr := uploadWholeArchive(t, h, dest, "s1", data)
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive destination "+dest+" is not empty")
		_, rpcErr = uploadWholeArchive(t, h, dest, "s2", data)
		wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "archive destination "+dest+" is not empty")
	})
	t.Run("concurrent", func(t *testing.T) {
		h := &FileHandlers{}
		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		data := buildTarGz(t, fileEntry("a.txt", "alpha", 0o644))
		for _, id := range []string{"x1", "x2", "x3", "x4"} {
			if _, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, id, 0, data, false)); rpcErr != nil {
				t.Fatal(rpcErr)
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		successes := 0
		for _, id := range []string{"x1", "x2", "x3", "x4"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, rpcErr := archiveUploadCtx(context.Background(), t, h, archiveChunk(dest, id, int64(len(data)), nil, true))
				mu.Lock()
				defer mu.Unlock()
				if rpcErr == nil {
					successes++
				} else if rpcErr.Code != proto.ErrInvalidRequest {
					t.Errorf("unexpected error %+v", rpcErr)
				}
			}()
		}
		wg.Wait()
		if successes != 1 {
			t.Fatalf("%d commits succeeded, want exactly one", successes)
		}
		if got := readString(t, filepath.Join(dest, "a.txt")); got != "alpha" {
			t.Fatalf("a.txt = %q", got)
		}
	})
}
