package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// registerArchiveSnapshot registers a temp file as an archive snapshot whose
// cleanup counts its runs and records whether the handle was already closed.
func registerArchiveSnapshot(t *testing.T, h *FileHandlers, dirPath string) (id string, s *snapshot, cleanups *int, closedAtCleanup *bool) {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "a.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	cleanups, closedAtCleanup = new(int), new(bool)
	id, s, rpcErr := h.registerSnapshot(file, dirPath, info, "abc", true, func() {
		*cleanups++
		_, statErr := file.Stat()
		*closedAtCleanup = statErr != nil
	})
	if rpcErr != nil {
		t.Fatalf("registerSnapshot: %+v", rpcErr)
	}
	return id, s, cleanups, closedAtCleanup
}

// releaseSnapshotsAtCleanup closes every open snapshot at test cleanup. Call it
// after the test created the directories that hold the snapshotted files:
// cleanups run in reverse order of registration.
func releaseSnapshotsAtCleanup(t *testing.T, h *FileHandlers) {
	t.Helper()
	t.Cleanup(func() {
		h.snapMu.Lock()
		defer h.snapMu.Unlock()
		for id, s := range h.snapshots {
			s.mu.Lock()
			releaseSnapshotLocked(s)
			s.mu.Unlock()
			delete(h.snapshots, id)
		}
	})
}

func TestSnapshotCleanup_RunsOnceAfterCloseOnRelease(t *testing.T) {
	h := &FileHandlers{}
	id, s, cleanups, closedAtCleanup := registerArchiveSnapshot(t, h, "/dir")
	s.mu.Lock()
	h.closeSnapshotLocked(id, s)
	h.closeSnapshotLocked(id, s)
	s.mu.Unlock()
	if *cleanups != 1 {
		t.Fatalf("cleanup ran %d times, want 1", *cleanups)
	}
	if !*closedAtCleanup {
		t.Fatal("cleanup ran before the handle was closed")
	}
	if h.lookupSnapshot(id) != nil {
		t.Fatal("snapshot still in the table after close")
	}
}

func TestSnapshotCleanup_RunsOnIdleSweep(t *testing.T) {
	h := &FileHandlers{}
	now := time.Now()
	original := snapshotNow
	snapshotNow = func() time.Time { return now }
	defer func() { snapshotNow = original }()

	id, _, cleanups, closedAtCleanup := registerArchiveSnapshot(t, h, "/dir")
	now = now.Add(snapshotIdleTTL + time.Second)
	if h.lookupSnapshot(id) != nil {
		t.Fatal("idle snapshot survived the sweep")
	}
	if *cleanups != 1 || !*closedAtCleanup {
		t.Fatalf("cleanup runs = %d (closed first = %v), want 1 (true)", *cleanups, *closedAtCleanup)
	}
}

func TestSnapshotRegister_FullTableClosesFileWithoutCleanup(t *testing.T) {
	h := &FileHandlers{}
	for i := 0; i < maxSnapshots; i++ {
		registerArchiveSnapshot(t, h, "/dir")
	}
	releaseSnapshotsAtCleanup(t, h)
	if h.snapshotSlotAvailable() {
		t.Fatal("snapshotSlotAvailable = true with a full table")
	}
	file, err := os.Create(filepath.Join(t.TempDir(), "extra"))
	if err != nil {
		t.Fatal(err)
	}
	info, _ := file.Stat()
	ran := false
	_, _, rpcErr := h.registerSnapshot(file, "/dir", info, "abc", true, func() { ran = true })
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "too many open snapshots" {
		t.Fatalf("registerSnapshot = %+v, want invalid_request: too many open snapshots", rpcErr)
	}
	if ran {
		t.Fatal("cleanup ran for a snapshot that was never registered")
	}
	if _, statErr := file.Stat(); statErr == nil {
		t.Fatal("registerSnapshot left the file open on failure")
	}
}

func TestSnapshotKinds_AreNotInterchangeable(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	archiveID, _, _, _ := registerArchiveSnapshot(t, h, dir)
	defer releaseSnapshotsAtCleanup(t, h)

	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: dir, SnapshotID: archiveID})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "snapshot_id belongs to directory_download" {
		t.Fatalf("file.read on an archive snapshot = %+v", rpcErr)
	}
	_, rpcErr = downloadRPC(t, h, FileDownloadParams{Path: dir, DownloadID: archiveID})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "download_id was opened by directory_download" {
		t.Fatalf("file.download on an archive snapshot = %+v", rpcErr)
	}

	path := writeTemp(t, t.TempDir(), "f.bin", "hello")
	start := mustDownload(t, h, FileDownloadParams{Path: path})
	_, rpcErr = h.downloadChunk(path, FileDownloadParams{Path: path, DownloadID: start.DownloadID}, true)
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "download_id was opened by file_download" {
		t.Fatalf("directory download on a file snapshot = %+v", rpcErr)
	}
}
