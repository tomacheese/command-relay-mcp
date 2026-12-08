package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

const downloadChunk = int(proto.MaxFileDownloadChunkBytes)

func downloadRPCCtx(ctx context.Context, t *testing.T, h *FileHandlers, p FileDownloadParams) (FileDownloadResult, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	out, rpcErr := h.Download(ctx, raw)
	if rpcErr != nil {
		return FileDownloadResult{}, rpcErr
	}
	return out.(FileDownloadResult), nil
}

func downloadRPC(t *testing.T, h *FileHandlers, p FileDownloadParams) (FileDownloadResult, *proto.RPCError) {
	t.Helper()
	return downloadRPCCtx(context.Background(), t, h, p)
}

func mustDownload(t *testing.T, h *FileHandlers, p FileDownloadParams) FileDownloadResult {
	t.Helper()
	res, rpcErr := downloadRPC(t, h, p)
	if rpcErr != nil {
		t.Fatalf("Download: %+v", rpcErr)
	}
	return res
}

// decodeChunk returns the decoded bytes of a chunk, gunzipping when needed.
func decodeChunk(t *testing.T, c *FileDownloadChunk) []byte {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(c.ContentBase64)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if c.Encoding == "gzip" {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		if raw, err = io.ReadAll(zr); err != nil {
			t.Fatalf("gunzip: %v", err)
		}
	}
	return raw
}

func writeBytes(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func randomBytes(n int, seed int64) []byte {
	data := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(data)
	return data
}

func TestDownload_ChunksReassembleBeyondFileReadCap(t *testing.T) {
	h := &FileHandlers{}
	content := randomBytes(int(proto.MaxFileReadBytes)+123, 110)
	path := writeBytes(t, t.TempDir(), "big.bin", content)

	start := mustDownload(t, h, FileDownloadParams{Path: path})
	if start.Chunk != nil || start.DownloadID == "" || start.Size != int64(len(content)) || start.MTime == "" {
		t.Fatalf("start = %+v, want identity without a chunk", start)
	}
	if start.SHA256 != digestHex(content) {
		t.Fatalf("start sha256 = %s, want %s", start.SHA256, digestHex(content))
	}

	var got []byte
	for {
		res := mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(int64(len(got)))})
		c := res.Chunk
		if c == nil || c.Offset != int64(len(got)) || c.Encoding != "identity" {
			t.Fatalf("chunk = %+v at offset %d", c, len(got))
		}
		data := decodeChunk(t, c)
		if int64(len(data)) != c.Length || c.Length > proto.MaxFileDownloadChunkBytes || c.ChunkSHA256 != digestHex(data) {
			t.Fatalf("chunk at %d: length %d (decoded %d), chunk_sha256 %s", len(got), c.Length, len(data), c.ChunkSHA256)
		}
		got = append(got, data...)
		if !c.HasMore {
			break
		}
	}
	if !bytes.Equal(got, content) || digestHex(got) != start.SHA256 {
		t.Fatalf("reassembled %d bytes differ from the source (%d bytes)", len(got), len(content))
	}
	if len(h.snapshots) != 0 {
		t.Fatalf("%d snapshots still open after the final chunk", len(h.snapshots))
	}
}

func TestDownload_ResumeFromMiddleOffsetAndAfterExpiry(t *testing.T) {
	h := &FileHandlers{}
	content := randomBytes(3*downloadChunk+5, 7)
	path := writeBytes(t, t.TempDir(), "f.bin", content)
	now := time.Now()
	snapshotNow = func() time.Time { return now }
	t.Cleanup(func() { snapshotNow = time.Now })

	start := mustDownload(t, h, FileDownloadParams{Path: path})
	mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(0)})
	middle := int64(downloadChunk + 1000)
	res := mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(middle), MaxBytes: ptr(4096)})
	if !bytes.Equal(decodeChunk(t, res.Chunk), content[middle:middle+4096]) {
		t.Fatalf("chunk at middle offset %d differs from the source", middle)
	}
	res = mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(0), MaxBytes: ptr(16)})
	if !bytes.Equal(decodeChunk(t, res.Chunk), content[:16]) {
		t.Fatal("re-fetched earlier chunk differs from the source")
	}

	got := append([]byte(nil), content[:2*downloadChunk]...)
	now = now.Add(snapshotIdleTTL + time.Second)
	_, rpcErr := downloadRPC(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(int64(len(got)))})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")

	again := mustDownload(t, h, FileDownloadParams{Path: path})
	if again.Size != start.Size || again.MTime != start.MTime || again.SHA256 != start.SHA256 || again.DownloadID == start.DownloadID {
		t.Fatalf("restarted snapshot = %+v, want same size, mtime and sha256 under a new id (first %+v)", again, start)
	}
	for {
		res := mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: again.DownloadID, Offset: ptr(int64(len(got)))})
		got = append(got, decodeChunk(t, res.Chunk)...)
		if !res.Chunk.HasMore {
			break
		}
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("resumed download differs from the source: %d vs %d bytes", len(got), len(content))
	}
}

func TestDownload_ModificationDetected(t *testing.T) {
	h := &FileHandlers{}
	path := writeBytes(t, t.TempDir(), "f.bin", randomBytes(10, 1))
	start := mustDownload(t, h, FileDownloadParams{Path: path})
	mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, MaxBytes: ptr(4)})

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("more"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	_, rpcErr := downloadRPC(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(4)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotChanged, path+" was modified after the snapshot was taken")
	_, rpcErr = downloadRPC(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(4)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
}

func TestDownload_ModificationDuringStartHash(t *testing.T) {
	for name, mutate := range map[string]func(path string) error{
		"append": func(path string) error {
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = f.WriteString("more")
			return err
		},
		"truncate": func(path string) error { return os.Truncate(path, 3) },
	} {
		t.Run(name, func(t *testing.T) {
			h := &FileHandlers{}
			path := writeBytes(t, t.TempDir(), "f.bin", randomBytes(10, 2))
			downloadAfterHash = func() {
				if err := mutate(path); err != nil {
					t.Error(err)
				}
			}
			t.Cleanup(func() { downloadAfterHash = func() {} })

			_, rpcErr := downloadRPC(t, h, FileDownloadParams{Path: path})
			wantRPCError(t, rpcErr, proto.ErrSnapshotChanged, path+" was modified after the snapshot was taken")
			if len(h.snapshots) != 0 {
				t.Fatalf("%d snapshots left open after a failed start", len(h.snapshots))
			}
		})
	}
}

func TestDownload_CancelledContextDuringStartLeavesNoSnapshot(t *testing.T) {
	h := &FileHandlers{}
	path := writeBytes(t, t.TempDir(), "f.bin", randomBytes(2<<20, 3))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, rpcErr := downloadRPCCtx(ctx, t, h, FileDownloadParams{Path: path})
	wantRPCError(t, rpcErr, proto.ErrTimeout, "file download was canceled")
	if len(h.snapshots) != 0 {
		t.Fatalf("%d snapshots left open after a cancelled start", len(h.snapshots))
	}
}

func TestDownload_GzipRoundTrip(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	closeSnapshotsOnCleanup(t, h)
	text := []byte(strings.Repeat("2026-12-08 INFO request handled path=/api/v1/items status=200\n", 32<<10))
	textPath := writeBytes(t, dir, "log.txt", text)
	start := mustDownload(t, h, FileDownloadParams{Path: textPath})

	plain := mustDownload(t, h, FileDownloadParams{Path: textPath, DownloadID: start.DownloadID, Offset: ptr(0), MaxBytes: ptr(1 << 20)}).Chunk
	packed := mustDownload(t, h, FileDownloadParams{Path: textPath, DownloadID: start.DownloadID, Offset: ptr(0), MaxBytes: ptr(1 << 20), Encoding: "gzip"}).Chunk
	if packed.Encoding != "gzip" || len(packed.ContentBase64) >= len(plain.ContentBase64) {
		t.Fatalf("gzip chunk: encoding %s, %d base64 bytes, plain %d", packed.Encoding, len(packed.ContentBase64), len(plain.ContentBase64))
	}
	data := decodeChunk(t, packed)
	if !bytes.Equal(data, text[:1<<20]) || packed.ChunkSHA256 != digestHex(data) || packed.Length != 1<<20 || packed.ChunkSHA256 != plain.ChunkSHA256 {
		t.Fatalf("gzip chunk does not round-trip: length %d, chunk_sha256 %s, plain %s", packed.Length, packed.ChunkSHA256, plain.ChunkSHA256)
	}

	random := randomBytes(64<<10, 4)
	randomPath := writeBytes(t, dir, "rand.bin", random)
	rstart := mustDownload(t, h, FileDownloadParams{Path: randomPath})
	res := mustDownload(t, h, FileDownloadParams{Path: randomPath, DownloadID: rstart.DownloadID, Encoding: "gzip"})
	if res.Chunk.Encoding != "identity" || !bytes.Equal(decodeChunk(t, res.Chunk), random) {
		t.Fatalf("incompressible chunk: encoding %s, want identity with the plain bytes", res.Chunk.Encoding)
	}
}

func TestDownload_ZeroLengthFileAndOffsetAtSize(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	empty := writeBytes(t, dir, "empty", nil)
	start := mustDownload(t, h, FileDownloadParams{Path: empty})
	if start.Size != 0 || start.SHA256 != digestHex(nil) {
		t.Fatalf("start = %+v, want size 0 and the empty digest", start)
	}
	res := mustDownload(t, h, FileDownloadParams{Path: empty, DownloadID: start.DownloadID})
	if res.Chunk.Length != 0 || res.Chunk.HasMore || res.Chunk.ContentBase64 != "" || res.Chunk.ChunkSHA256 != digestHex(nil) {
		t.Fatalf("empty file chunk = %+v", res.Chunk)
	}

	path := writeBytes(t, dir, "ten", []byte("0123456789"))
	start = mustDownload(t, h, FileDownloadParams{Path: path})
	res = mustDownload(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(10)})
	if res.Chunk.Length != 0 || res.Chunk.HasMore {
		t.Fatalf("chunk at offset == size = %+v, want empty and final", res.Chunk)
	}
	_, rpcErr := downloadRPC(t, h, FileDownloadParams{Path: path, DownloadID: start.DownloadID, Offset: ptr(10)})
	wantRPCError(t, rpcErr, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed")
}

func TestDownload_RejectsBadRequests(t *testing.T) {
	h := &FileHandlers{}
	dir := t.TempDir()
	closeSnapshotsOnCleanup(t, h)
	a := writeTemp(t, dir, "a", "0123456789")
	b := writeTemp(t, dir, "b", "0123456789")
	start := mustDownload(t, h, FileDownloadParams{Path: a})
	readSnap := mustRead(t, h, FileReadParams{Path: a, Snapshot: true, MaxBytes: ptr(1)})
	id := start.DownloadID

	for name, tc := range map[string]struct {
		params  FileDownloadParams
		code    string
		message string
	}{
		"unknown encoding":      {FileDownloadParams{Path: a, DownloadID: id, Encoding: "zstd"}, proto.ErrInvalidRequest, `encoding must be "identity" or "gzip", got "zstd"`},
		"max_bytes zero":        {FileDownloadParams{Path: a, DownloadID: id, MaxBytes: ptr(0)}, proto.ErrInvalidRequest, "max_bytes must be between 1 and 2097152, got 0"},
		"max_bytes too large":   {FileDownloadParams{Path: a, DownloadID: id, MaxBytes: ptr(2<<20 + 1)}, proto.ErrInvalidRequest, "max_bytes must be between 1 and 2097152, got 2097153"},
		"negative offset":       {FileDownloadParams{Path: a, DownloadID: id, Offset: ptr(-1)}, proto.ErrInvalidRequest, "offset must not be negative, got -1"},
		"offset beyond size":    {FileDownloadParams{Path: a, DownloadID: id, Offset: ptr(11)}, proto.ErrInvalidRequest, "offset 11 exceeds file size 10"},
		"offset on start":       {FileDownloadParams{Path: a, Offset: ptr(0)}, proto.ErrInvalidRequest, "offset is only valid with download_id"},
		"max_bytes on start":    {FileDownloadParams{Path: a, MaxBytes: ptr(1)}, proto.ErrInvalidRequest, "max_bytes is only valid with download_id"},
		"encoding on start":     {FileDownloadParams{Path: a, Encoding: "gzip"}, proto.ErrInvalidRequest, "encoding is only valid with download_id"},
		"other path":            {FileDownloadParams{Path: b, DownloadID: id}, proto.ErrInvalidRequest, "download_id was opened for " + a + ", not " + b},
		"file_read snapshot id": {FileDownloadParams{Path: a, DownloadID: readSnap.SnapshotID}, proto.ErrInvalidRequest, "download_id was not opened by file_download"},
		"unknown id":            {FileDownloadParams{Path: a, DownloadID: "nope"}, proto.ErrSnapshotExpired, "snapshot is unknown, expired or already closed"},
		"directory":             {FileDownloadParams{Path: dir}, proto.ErrInvalidRequest, "file.read only supports regular files"},
		"empty path":            {FileDownloadParams{}, proto.ErrInvalidRequest, "path must not be empty"},
	} {
		t.Run(name, func(t *testing.T) {
			_, rpcErr := downloadRPC(t, h, tc.params)
			wantRPCError(t, rpcErr, tc.code, tc.message)
		})
	}
}
