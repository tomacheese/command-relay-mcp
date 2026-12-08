package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// useArchiveTempDir points the temporary archive at a test-owned directory so
// leftovers can be counted.
func useArchiveTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	original := archiveTempDir
	archiveTempDir = func() string { return dir }
	t.Cleanup(func() { archiveTempDir = original })
	return dir
}

func tempArchives(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "command-relay-dir-") {
			names = append(names, e.Name())
		}
	}
	return names
}

func dirCall(ctx context.Context, t *testing.T, h *FileHandlers, p DirectoryDownloadParams) (any, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	return h.DirectoryDownload(ctx, raw)
}

func startDir(t *testing.T, h *FileHandlers, path string, max int64, exclude ...string) (DirectoryDownloadResult, *proto.RPCError) {
	t.Helper()
	out, rpcErr := dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: path, MaxArchiveBytes: &max, Exclude: exclude})
	if rpcErr != nil {
		return DirectoryDownloadResult{}, rpcErr
	}
	return out.(DirectoryDownloadResult), nil
}

func mustStartDir(t *testing.T, h *FileHandlers, path string, max int64, exclude ...string) DirectoryDownloadResult {
	t.Helper()
	res, rpcErr := startDir(t, h, path, max, exclude...)
	if rpcErr != nil {
		t.Fatalf("directory.download start: %+v", rpcErr)
	}
	return res
}

// fetchDirArchive reads every chunk of a started directory download.
func fetchDirArchive(t *testing.T, h *FileHandlers, path, id, encoding string) []byte {
	t.Helper()
	var got []byte
	for {
		out, rpcErr := dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: path, DownloadID: id, Offset: ptr(int64(len(got))), Encoding: encoding})
		if rpcErr != nil {
			t.Fatalf("chunk at %d: %+v", len(got), rpcErr)
		}
		c := out.(FileDownloadResult).Chunk
		got = append(got, decodeChunk(t, c)...)
		if !c.HasMore {
			return got
		}
	}
}

func rpcCode(rpcErr *proto.RPCError) string {
	if rpcErr == nil {
		return ""
	}
	return rpcErr.Code + ": " + rpcErr.Message
}

func TestDirectoryDownload_ChunksReassembleAndExtractToTheSourceTree(t *testing.T) {
	for _, encoding := range []string{"identity", "gzip"} {
		t.Run(encoding, func(t *testing.T) {
			tempDir := useArchiveTempDir(t)
			h := &FileHandlers{}
			src := tempRoot(t)
			big := randomBytes(3<<20, 109)
			writeBytes(t, src, "big.bin", big)
			writeTree(t, src, map[string]string{"sub/a.txt": "alpha", "sub/deep/b.txt": "bravo"})

			start := mustStartDir(t, h, src, 1<<30)
			if start.Chunk != nil || start.DownloadID == "" || start.Entries != 5 || start.SkippedSymlinks != 0 || start.SkippedOther != 0 {
				t.Fatalf("start = %+v, want identity, no chunk, 5 entries", start)
			}
			if got := tempArchives(t, tempDir); len(got) != 1 {
				t.Fatalf("temp archives while open = %v, want exactly one", got)
			}

			archive := fetchDirArchive(t, h, src, start.DownloadID, encoding)
			if int64(len(archive)) != start.Size || digestHex(archive) != start.SHA256 {
				t.Fatalf("assembled %d bytes sha256 %s, start says %d bytes sha256 %s", len(archive), digestHex(archive), start.Size, start.SHA256)
			}
			staging := t.TempDir()
			if _, err := extractBytes(archive, staging); err != nil {
				t.Fatalf("extractArchive: %v", err)
			}
			if got, _ := os.ReadFile(filepath.Join(staging, "big.bin")); !bytes.Equal(got, big) {
				t.Fatal("big.bin differs after the round trip")
			}
			if got, _ := os.ReadFile(filepath.Join(staging, "sub", "deep", "b.txt")); string(got) != "bravo" {
				t.Fatalf("sub/deep/b.txt = %q", got)
			}
			if got := tempArchives(t, tempDir); len(got) != 0 {
				t.Fatalf("temp archives after the final chunk = %v, want none", got)
			}
			if len(h.snapshots) != 0 {
				t.Fatalf("%d snapshots open after the final chunk", len(h.snapshots))
			}
		})
	}
}

func TestDirectoryDownload_ExcludeAndEntryCounts(t *testing.T) {
	useArchiveTempDir(t)
	h := &FileHandlers{}
	src := tempRoot(t)
	writeTree(t, src, map[string]string{"keep.txt": "k", "drop.log": "d", "cache/x": "x", "a/keep.txt": "k"})
	start := mustStartDir(t, h, src, 1<<30, "*.log", "cache")
	if start.Entries != 3 {
		t.Fatalf("entries = %d, want 3 (keep.txt, a/, a/keep.txt)", start.Entries)
	}
	staging := t.TempDir()
	if _, err := extractBytes(fetchDirArchive(t, h, src, start.DownloadID, ""), staging); err != nil {
		t.Fatal(err)
	}
	if tree := listTree(t, staging); !equalStrings(tree, []string{"a/", "a/keep.txt", "keep.txt"}) {
		t.Fatalf("tree = %v", tree)
	}
}

func TestDirectoryDownload_TempArchiveInsideTheSourceIsNotPacked(t *testing.T) {
	src := tempRoot(t)
	archiveTempDir = func() string { return src }
	t.Cleanup(func() { archiveTempDir = os.TempDir })
	h := &FileHandlers{}
	writeTree(t, src, map[string]string{"keep.txt": strings.Repeat("k", 1<<20)})
	start := mustStartDir(t, h, src, 1<<30)
	if start.Entries != 1 || start.SkippedOther != 1 {
		t.Fatalf("entries = %d, skipped_other = %d, want 1 and 1", start.Entries, start.SkippedOther)
	}
	staging := t.TempDir()
	if _, err := extractBytes(fetchDirArchive(t, h, src, start.DownloadID, ""), staging); err != nil {
		t.Fatal(err)
	}
	if tree := listTree(t, staging); !equalStrings(tree, []string{"keep.txt"}) {
		t.Fatalf("tree = %v, want [keep.txt]", tree)
	}
}

func TestDirectoryDownload_SizeCapFailsBeforeAnyDownloadID(t *testing.T) {
	tempDir := useArchiveTempDir(t)
	h := &FileHandlers{}
	src := tempRoot(t)
	writeBytes(t, src, "random.bin", randomBytes(64<<10, 109))

	_, rpcErr := startDir(t, h, src, 1000)
	want := "archive_too_large: archive too large: the compressed archive exceeds max_archive_bytes 1000"
	if rpcCode(rpcErr) != want {
		t.Fatalf("error = %q, want %q", rpcCode(rpcErr), want)
	}
	if got := tempArchives(t, tempDir); len(got) != 0 {
		t.Fatalf("temp archives after a too-large start = %v, want none", got)
	}
	if len(h.snapshots) != 0 {
		t.Fatalf("%d snapshots registered by a failed start", len(h.snapshots))
	}
}

func TestDirectoryDownload_SourceChangeDuringStart(t *testing.T) {
	tempDir := useArchiveTempDir(t)
	h := &FileHandlers{}
	src := tempRoot(t)
	target := writeTemp(t, src, "f.txt", "0123456789")
	packAfterHeader = func(path string) {
		if err := os.Truncate(path, 2); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { packAfterHeader = func(string) {} }()

	_, rpcErr := startDir(t, h, src, 1<<30)
	if want := "snapshot_changed: source file changed while packing: " + target; rpcCode(rpcErr) != want {
		t.Fatalf("error = %q, want %q", rpcCode(rpcErr), want)
	}
	if got := tempArchives(t, tempDir); len(got) != 0 {
		t.Fatalf("temp archives = %v, want none", got)
	}
}

func TestDirectoryDownload_CleanupOnEveryRelease(t *testing.T) {
	t.Run("archive modified before a chunk call", func(t *testing.T) {
		tempDir := useArchiveTempDir(t)
		h := &FileHandlers{}
		src := tempRoot(t)
		writeTree(t, src, map[string]string{"a.txt": "alpha"})
		start := mustStartDir(t, h, src, 1<<30)
		archive := filepath.Join(tempDir, tempArchives(t, tempDir)[0])
		f, err := os.OpenFile(archive, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString("x")
		f.Close()

		_, rpcErr := dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: src, DownloadID: start.DownloadID, Offset: ptr(int64(0))})
		if rpcErr == nil || rpcErr.Code != proto.ErrSnapshotChanged {
			t.Fatalf("chunk error = %+v, want snapshot_changed", rpcErr)
		}
		if got := tempArchives(t, tempDir); len(got) != 0 {
			t.Fatalf("temp archives after snapshot_changed = %v, want none", got)
		}
	})

	t.Run("idle expiry swept by another snapshot call", func(t *testing.T) {
		tempDir := useArchiveTempDir(t)
		h := &FileHandlers{}
		now := time.Now()
		original := snapshotNow
		snapshotNow = func() time.Time { return now }
		defer func() { snapshotNow = original }()

		src := tempRoot(t)
		writeTree(t, src, map[string]string{"a.txt": "alpha"})
		start := mustStartDir(t, h, src, 1<<30)
		now = now.Add(snapshotIdleTTL + time.Second)
		if h.lookupSnapshot("any-other-id") != nil {
			t.Fatal("unexpected snapshot")
		}
		if got := tempArchives(t, tempDir); len(got) != 0 {
			t.Fatalf("temp archives after idle expiry = %v, want none", got)
		}
		_, rpcErr := dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: src, DownloadID: start.DownloadID, Offset: ptr(int64(0))})
		if rpcErr == nil || rpcErr.Code != proto.ErrSnapshotExpired {
			t.Fatalf("chunk after expiry = %+v, want snapshot_expired", rpcErr)
		}
	})

	t.Run("canceled start", func(t *testing.T) {
		tempDir := useArchiveTempDir(t)
		h := &FileHandlers{}
		src := tempRoot(t)
		writeTree(t, src, map[string]string{"a.txt": "alpha"})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, rpcErr := dirCall(ctx, t, h, DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1 << 20))})
		if want := "timeout: directory download was canceled"; rpcCode(rpcErr) != want {
			t.Fatalf("error = %q, want %q", rpcCode(rpcErr), want)
		}
		if got := tempArchives(t, tempDir); len(got) != 0 || len(h.snapshots) != 0 {
			t.Fatalf("temp archives = %v, snapshots = %d; want none", got, len(h.snapshots))
		}
	})
}

func TestDirectoryDownload_SnapshotKindsAreNotInterchangeable(t *testing.T) {
	useArchiveTempDir(t)
	h := &FileHandlers{}
	defer releaseSnapshotsAtCleanup(t, h)
	src := tempRoot(t)
	writeTree(t, src, map[string]string{"a.txt": "alpha"})
	start := mustStartDir(t, h, src, 1<<30)

	_, rpcErr := downloadRPC(t, h, FileDownloadParams{Path: src, DownloadID: start.DownloadID, Offset: ptr(int64(0))})
	if want := "invalid_request: download_id was opened by directory_download"; rpcCode(rpcErr) != want {
		t.Fatalf("file.download on a directory id = %q, want %q", rpcCode(rpcErr), want)
	}
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: src, SnapshotID: start.DownloadID})
	if want := "invalid_request: snapshot_id belongs to directory_download"; rpcCode(rpcErr) != want {
		t.Fatalf("file.read on a directory id = %q, want %q", rpcCode(rpcErr), want)
	}

	file := writeTemp(t, t.TempDir(), "f.bin", "hello")
	fileStart := mustDownload(t, h, FileDownloadParams{Path: file})
	_, rpcErr = dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: file, DownloadID: fileStart.DownloadID, Offset: ptr(int64(0))})
	if want := "invalid_request: download_id was opened by file_download"; rpcCode(rpcErr) != want {
		t.Fatalf("directory.download on a file id = %q, want %q", rpcCode(rpcErr), want)
	}
}

func TestDirectoryDownload_ParameterValidation(t *testing.T) {
	useArchiveTempDir(t)
	h := &FileHandlers{}
	src := tempRoot(t)
	file := writeTemp(t, src, "f.txt", "x")
	patterns := make([]string, 65)
	for i := range patterns {
		patterns[i] = "p"
	}
	tests := []struct {
		name string
		p    DirectoryDownloadParams
		want string
	}{
		{"max_archive_bytes missing", DirectoryDownloadParams{Path: src}, "invalid_request: max_archive_bytes is required"},
		{"max_archive_bytes zero", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(0))}, "invalid_request: max_archive_bytes must be at least 1, got 0"},
		{"offset on start", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), Offset: ptr(int64(0))}, "invalid_request: offset is only valid with download_id"},
		{"max_bytes on start", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), MaxBytes: ptr(int64(1))}, "invalid_request: max_bytes is only valid with download_id"},
		{"encoding on start", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), Encoding: "gzip"}, "invalid_request: encoding is only valid with download_id"},
		{"too many excludes", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), Exclude: patterns}, "invalid_request: exclude must have at most 64 patterns, got 65"},
		{"invalid glob", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), Exclude: []string{"[a"}}, `invalid_request: exclude "[a" is not a valid glob: syntax error in pattern`},
		{"glob with a slash", DirectoryDownloadParams{Path: src, MaxArchiveBytes: ptr(int64(1)), Exclude: []string{"a/b"}}, `invalid_request: exclude "a/b" must not contain any of / \ { } !`},
		{"max_archive_bytes on a chunk call", DirectoryDownloadParams{Path: src, DownloadID: "x", MaxArchiveBytes: ptr(int64(1))}, "invalid_request: max_archive_bytes is only valid without download_id"},
		{"exclude on a chunk call", DirectoryDownloadParams{Path: src, DownloadID: "x", Exclude: []string{"a"}}, "invalid_request: exclude is only valid without download_id"},
		{"not a directory", DirectoryDownloadParams{Path: file, MaxArchiveBytes: ptr(int64(1))}, "invalid_request: " + file + " is not a directory"},
		{"empty path", DirectoryDownloadParams{MaxArchiveBytes: ptr(int64(1))}, "invalid_request: path must not be empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, rpcErr := dirCall(context.Background(), t, h, tt.p)
			if rpcCode(rpcErr) != tt.want {
				t.Fatalf("error = %q, want %q", rpcCode(rpcErr), tt.want)
			}
		})
	}
	t.Run("missing directory", func(t *testing.T) {
		_, rpcErr := dirCall(context.Background(), t, h, DirectoryDownloadParams{Path: filepath.Join(src, "nope"), MaxArchiveBytes: ptr(int64(1))})
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
			t.Fatalf("error = %+v, want invalid_request", rpcErr)
		}
	})
}

func TestDirectoryDownload_FullSnapshotTableFailsBeforePacking(t *testing.T) {
	tempDir := useArchiveTempDir(t)
	h := &FileHandlers{}
	defer releaseSnapshotsAtCleanup(t, h)
	file := writeTemp(t, t.TempDir(), "f.bin", "hello")
	for i := 0; i < maxSnapshots; i++ {
		mustDownload(t, h, FileDownloadParams{Path: file})
	}
	packed := false
	packBeforeOpen = func(string) { packed = true }
	defer func() { packBeforeOpen = func(string) {} }()

	src := tempRoot(t)
	writeTree(t, src, map[string]string{"a.txt": "alpha"})
	_, rpcErr := startDir(t, h, src, 1<<30)
	if want := "invalid_request: too many open snapshots"; rpcCode(rpcErr) != want {
		t.Fatalf("error = %q, want %q", rpcCode(rpcErr), want)
	}
	if packed || len(tempArchives(t, tempDir)) != 0 {
		t.Fatalf("a pack ran or left an archive behind (packed=%v)", packed)
	}
}
