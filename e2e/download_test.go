package e2e

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"command-relay-mcp/agent"
)

func sha256HexOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func downloadChunkBytes(t *testing.T, c *agent.FileDownloadChunk) []byte {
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

func TestE2E_FileDownloadChunksResumeAndModification(t *testing.T) {
	h := newHarness(t)
	const chunkSize = 2 << 20
	content := make([]byte, 3*chunkSize+7)
	rand.New(rand.NewSource(110)).Read(content)
	path := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	var start agent.FileDownloadResult
	h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path}, &start)
	if start.Chunk != nil || start.Size != int64(len(content)) || start.SHA256 != sha256HexOf(content) {
		t.Fatalf("start = %+v, want size %d and sha256 %s", start, len(content), sha256HexOf(content))
	}

	fetch := func(offset int) *agent.FileDownloadChunk {
		t.Helper()
		var out agent.FileDownloadResult
		h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path, "download_id": start.DownloadID, "offset": offset}, &out)
		if out.Chunk == nil || out.Chunk.Offset != int64(offset) {
			t.Fatalf("chunk = %+v at offset %d", out.Chunk, offset)
		}
		return out.Chunk
	}

	var got []byte
	got = append(got, downloadChunkBytes(t, fetch(0))...)
	got = append(got, downloadChunkBytes(t, fetch(len(got)))...)
	// Simulated interruption: the second chunk is requested again.
	got = got[:chunkSize]
	for {
		c := fetch(len(got))
		data := downloadChunkBytes(t, c)
		if c.ChunkSHA256 != sha256HexOf(data) {
			t.Fatalf("chunk_sha256 = %s at offset %d, want %s", c.ChunkSHA256, len(got), sha256HexOf(data))
		}
		got = append(got, data...)
		if !c.HasMore {
			break
		}
	}
	if !bytes.Equal(got, content) || sha256HexOf(got) != start.SHA256 {
		t.Fatalf("downloaded %d bytes, want %d identical bytes", len(got), len(content))
	}

	var again agent.FileDownloadResult
	h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path}, &again)
	h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path, "download_id": again.DownloadID, "max_bytes": 16}, &agent.FileDownloadResult{})
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("changed"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	msg := h.callToolExpectError(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path, "download_id": again.DownloadID, "offset": 16})
	if !strings.Contains(msg, "snapshot_changed") {
		t.Fatalf("error = %q, want snapshot_changed", msg)
	}
}

func TestE2E_FileDownloadGzipText(t *testing.T) {
	h := newHarness(t)
	text := []byte(strings.Repeat("2026-12-08 INFO request handled path=/api/v1/items status=200\n", 32<<10))
	path := filepath.Join(t.TempDir(), "log.txt")
	if err := os.WriteFile(path, text, 0o644); err != nil {
		t.Fatal(err)
	}
	var start agent.FileDownloadResult
	h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path}, &start)

	chunk := func(encoding string) *agent.FileDownloadChunk {
		t.Helper()
		var out agent.FileDownloadResult
		args := map[string]any{"device_id": "e2e-device", "path": path, "download_id": start.DownloadID, "offset": 0, "max_bytes": 1 << 20}
		if encoding != "" {
			args["encoding"] = encoding
		}
		h.callTool(t, "file_download", args, &out)
		return out.Chunk
	}
	plain, packed := chunk(""), chunk("gzip")
	if packed.Encoding != "gzip" || len(packed.ContentBase64) >= len(plain.ContentBase64) {
		t.Fatalf("gzip chunk: encoding %s, %d base64 bytes vs plain %d", packed.Encoding, len(packed.ContentBase64), len(plain.ContentBase64))
	}
	data := downloadChunkBytes(t, packed)
	if !bytes.Equal(data, text[:1<<20]) || packed.ChunkSHA256 != sha256HexOf(data) {
		t.Fatalf("gzip chunk does not round-trip (chunk_sha256 %s)", packed.ChunkSHA256)
	}
	// Reading the final chunk closes the snapshot so Windows can remove the temp directory.
	h.callTool(t, "file_download", map[string]any{"device_id": "e2e-device", "path": path, "download_id": start.DownloadID, "offset": len(text)}, &agent.FileDownloadResult{})
}
