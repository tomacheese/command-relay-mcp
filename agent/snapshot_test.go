package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func readFileRPC(t *testing.T, h *FileHandlers, p FileReadParams) (FileReadResult, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	out, rpcErr := h.Read(context.Background(), raw)
	if rpcErr != nil {
		return FileReadResult{}, rpcErr
	}
	return out.(FileReadResult), nil
}

func mustRead(t *testing.T, h *FileHandlers, p FileReadParams) FileReadResult {
	t.Helper()
	res, rpcErr := readFileRPC(t, h, p)
	if rpcErr != nil {
		t.Fatalf("Read: %+v", rpcErr)
	}
	return res
}

func decoded(t *testing.T, res FileReadResult) string {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(res.ContentBase64)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return string(data)
}

func writeTemp(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSnapshot_ChunkedReadEndsWithWholeFileHash(t *testing.T) {
	h := &FileHandlers{}
	const content = "0123456789"
	path := writeTemp(t, t.TempDir(), "f.bin", content)

	first := mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(4)})
	if first.SnapshotID == "" || decoded(t, first) != "0123" || !first.HasMore || first.SHA256 != "" || first.ChunkSHA256 != sumHex("0123") {
		t.Fatalf("first = %+v", first)
	}
	second := mustRead(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4), MaxBytes: ptr(4)})
	if decoded(t, second) != "4567" || !second.HasMore || second.SnapshotID != first.SnapshotID || second.Size != int64(len(content)) {
		t.Fatalf("second = %+v", second)
	}
	last := mustRead(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(8), MaxBytes: ptr(4)})
	if decoded(t, last) != "89" || last.HasMore || last.SHA256 != sumHex(content) || last.ChunkSHA256 != sumHex("89") {
		t.Fatalf("last = %+v", last)
	}

	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(0)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
	if len(h.snapshots) != 0 {
		t.Fatalf("%d snapshots still open after the transfer ended", len(h.snapshots))
	}
}

func TestSnapshot_WholeSmallFileClosesImmediately(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "abc")
	res := mustRead(t, h, FileReadParams{Path: path, Snapshot: true})
	if res.HasMore || res.SHA256 != sumHex("abc") || len(h.snapshots) != 0 {
		t.Fatalf("res = %+v, open snapshots = %d", res, len(h.snapshots))
	}
}

func TestSnapshot_ReadWithoutSnapshotCarriesChunkChecksum(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "0123456789")
	res := mustRead(t, h, FileReadParams{Path: path, Offset: ptr(2), MaxBytes: ptr(3)})
	if decoded(t, res) != "234" || res.ChunkSHA256 != sumHex("234") || res.SnapshotID != "" || res.SHA256 != "" {
		t.Fatalf("res = %+v", res)
	}
}

func TestSnapshot_InPlaceModificationIsDetectedAndClosesSnapshot(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "0123456789")
	first := mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(4)})

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("more"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4), MaxBytes: ptr(4)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotChanged, path+" was modified after the snapshot was taken")
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4), MaxBytes: ptr(4)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
}

func TestSnapshot_TruncationIsDetected(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "0123456789")
	first := mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(4)})
	if err := os.Truncate(path, 3); err != nil {
		t.Fatal(err)
	}
	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4), MaxBytes: ptr(4)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotChanged, path+" was modified after the snapshot was taken")
}

func TestSnapshot_IdleSnapshotExpires(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "0123456789")
	now := time.Now()
	snapshotNow = func() time.Time { return now }
	t.Cleanup(func() { snapshotNow = time.Now })

	first := mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(4)})
	now = now.Add(snapshotIdleTTL - time.Second)
	mustRead(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4), MaxBytes: ptr(4)})
	now = now.Add(snapshotIdleTTL + time.Second)

	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(8)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
	if len(h.snapshots) != 0 {
		t.Fatalf("%d snapshots still open after expiry", len(h.snapshots))
	}
}

// closeSnapshotsOnCleanup releases snapshots a test leaves open: Windows cannot
// delete a temp directory that holds an open file. Call it after t.TempDir so
// it runs first.
func closeSnapshotsOnCleanup(t *testing.T, h *FileHandlers) {
	t.Helper()
	t.Cleanup(func() {
		h.snapMu.Lock()
		defer h.snapMu.Unlock()
		for id, s := range h.snapshots {
			s.file.Close()
			delete(h.snapshots, id)
		}
	})
}

func TestSnapshot_LimitsOpenSnapshots(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	closeSnapshotsOnCleanup(t, h)
	var ids []string
	var paths []string
	for i := 0; i < maxSnapshots; i++ {
		path := writeTemp(t, dir, "f"+strconv.Itoa(i), "0123456789")
		paths = append(paths, path)
		ids = append(ids, mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(1)}).SnapshotID)
	}
	extra := writeTemp(t, dir, "extra", "0123456789")
	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: extra, Snapshot: true, MaxBytes: ptr(1)})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "too many open snapshots")

	mustRead(t, h, FileReadParams{Path: paths[0], SnapshotID: ids[0], Offset: ptr(1)})
	mustRead(t, h, FileReadParams{Path: extra, Snapshot: true, MaxBytes: ptr(1)})
}

func TestSnapshot_RejectsBadRequests(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	closeSnapshotsOnCleanup(t, h)
	a := writeTemp(t, dir, "a", "0123456789")
	b := writeTemp(t, dir, "b", "0123456789")
	open := mustRead(t, h, FileReadParams{Path: a, Snapshot: true, MaxBytes: ptr(1)})

	_, rpcErr := readFileRPC(t, h, FileReadParams{Path: a, Snapshot: true, SnapshotID: open.SnapshotID})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "snapshot and snapshot_id are mutually exclusive")
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: b, SnapshotID: open.SnapshotID})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "snapshot_id was opened for "+a+", not "+b)
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: a, SnapshotID: "nope"})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: dir, Snapshot: true})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "file.read only supports regular files")
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: a, Snapshot: true, Offset: ptr(99)})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "offset 99 exceeds file size 10")

	if len(h.snapshots) != 1 {
		t.Fatalf("%d snapshots open, want only the first one (rejected starts must not leak)", len(h.snapshots))
	}
	// A bad range on a live snapshot leaves it usable.
	_, rpcErr = readFileRPC(t, h, FileReadParams{Path: a, SnapshotID: open.SnapshotID, Offset: ptr(-1)})
	wantRPCError(t, rpcErr, proto.ErrInvalidRequest, "offset must not be negative")
	mustRead(t, h, FileReadParams{Path: a, SnapshotID: open.SnapshotID, Offset: ptr(1), MaxBytes: ptr(1)})
}
