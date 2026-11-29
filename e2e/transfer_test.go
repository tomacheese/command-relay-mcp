package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

type fileUploadOut struct {
	Received    int64  `json:"received"`
	ChunkSHA256 string `json:"chunk_sha256"`
	SHA256      string `json:"sha256"`
	Committed   bool   `json:"committed"`
}

type snapshotReadOut struct {
	ContentBase64 string `json:"content_base64"`
	Size          int64  `json:"size"`
	HasMore       bool   `json:"has_more"`
	ChunkSHA256   string `json:"chunk_sha256"`
	SnapshotID    string `json:"snapshot_id"`
	SHA256        string `json:"sha256"`
}

func TestE2E_ChunkedUploadResumeAndSnapshotDownload(t *testing.T) {
	h := newHarness(t)
	const chunkSize = 2 << 20
	content := make([]byte, 3*chunkSize+7)
	rand.New(rand.NewSource(88)).Read(content)
	sum := sha256.Sum256(content)
	wantSum := hex.EncodeToString(sum[:])
	dest := filepath.Join(t.TempDir(), "big.bin")

	upload := func(offset int64, chunk []byte, commit bool) fileUploadOut {
		t.Helper()
		args := map[string]any{
			"device_id": "e2e-device", "path": dest, "upload_id": "e2e-upload", "offset": offset,
			"content_base64": base64.StdEncoding.EncodeToString(chunk), "commit": commit,
		}
		if commit {
			args["expected_sha256"] = wantSum
		}
		var out fileUploadOut
		h.callTool(t, "file_upload", args, &out)
		return out
	}

	for i := int64(0); i < 2; i++ {
		upload(i*chunkSize, content[i*chunkSize:(i+1)*chunkSize], false)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("destination exists before commit: %v", err)
	}

	var state fileUploadOut
	h.callTool(t, "file_upload", map[string]any{"device_id": "e2e-device", "path": dest, "upload_id": "e2e-upload"}, &state)
	prefix := sha256.Sum256(content[:2*chunkSize])
	if state.Received != 2*chunkSize || state.SHA256 != hex.EncodeToString(prefix[:]) {
		t.Fatalf("state after interruption = %+v, want received %d and the prefix digest", state, 2*chunkSize)
	}

	upload(state.Received, content[state.Received:3*chunkSize], false)
	last := upload(3*chunkSize, content[3*chunkSize:], true)
	if !last.Committed || last.SHA256 != wantSum || last.Received != int64(len(content)) {
		t.Fatalf("commit = %+v, want committed with sha256 %s", last, wantSum)
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("destination differs from the source (read error %v)", err)
	}

	var downloaded []byte
	args := map[string]any{"device_id": "e2e-device", "path": dest, "snapshot": true, "max_bytes": chunkSize}
	var final snapshotReadOut
	for {
		var out snapshotReadOut
		h.callTool(t, "file_read", args, &out)
		chunk, err := base64.StdEncoding.DecodeString(out.ContentBase64)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		chunkSum := sha256.Sum256(chunk)
		if out.ChunkSHA256 != hex.EncodeToString(chunkSum[:]) {
			t.Fatalf("chunk_sha256 = %s at offset %d, want %x", out.ChunkSHA256, len(downloaded), chunkSum)
		}
		downloaded = append(downloaded, chunk...)
		if !out.HasMore {
			final = out
			break
		}
		args = map[string]any{"device_id": "e2e-device", "path": dest, "snapshot_id": out.SnapshotID, "offset": len(downloaded), "max_bytes": chunkSize}
	}
	if !bytes.Equal(downloaded, content) || final.SHA256 != wantSum {
		t.Fatalf("downloaded %d bytes with sha256 %q, want %d bytes with sha256 %s", len(downloaded), final.SHA256, len(content), wantSum)
	}
}
