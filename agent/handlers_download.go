package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	downloadEncodingIdentity = "identity"
	downloadEncodingGzip     = "gzip"
	downloadHashBlockBytes   = 1 << 20
)

// downloadAfterHash is a test seam that runs after the start call hashed the
// file and before it re-checks size and mtime.
var downloadAfterHash = func() {}

type FileDownloadParams struct {
	Path string `json:"path"`
	// DownloadID is empty on the start call and set on every chunk call.
	DownloadID string `json:"download_id,omitempty"`
	Offset     *int64 `json:"offset,omitempty"`
	MaxBytes   *int64 `json:"max_bytes,omitempty"`
	Encoding   string `json:"encoding,omitempty"`
}

// FileDownloadChunk describes decoded bytes: Offset and Length are positions
// in the original file and ChunkSHA256 covers the decoded bytes whatever
// Encoding was used for ContentBase64.
type FileDownloadChunk struct {
	Offset        int64  `json:"offset"`
	Length        int64  `json:"length"`
	Encoding      string `json:"encoding"`
	ContentBase64 string `json:"content_base64"`
	ChunkSHA256   string `json:"chunk_sha256"`
	HasMore       bool   `json:"has_more"`
}

// FileDownloadResult carries the snapshot identity on every response and a
// Chunk only for chunk calls.
type FileDownloadResult struct {
	DownloadID string             `json:"download_id"`
	Size       int64              `json:"size"`
	MTime      string             `json:"mtime"`
	SHA256     string             `json:"sha256"`
	Chunk      *FileDownloadChunk `json:"chunk,omitempty"`
}

func newFileDownloadResult(id string, s *snapshot) FileDownloadResult {
	return FileDownloadResult{DownloadID: id, Size: s.size, MTime: s.mtime.UTC().Format(time.RFC3339Nano), SHA256: s.sha256}
}

// Download implements file.download: a start call that pins a snapshot and
// returns its whole-file digest, and offset-addressed chunk calls against it.
func (h *FileHandlers) Download(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileDownloadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidUpload("%s", err.Error())
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if p.DownloadID == "" {
		return h.startDownload(ctx, path, p)
	}
	return h.downloadChunk(path, p, false)
}

func (h *FileHandlers) startDownload(ctx context.Context, path string, p FileDownloadParams) (any, *proto.RPCError) {
	switch {
	case p.Offset != nil:
		return nil, invalidUpload("offset is only valid with download_id")
	case p.MaxBytes != nil:
		return nil, invalidUpload("max_bytes is only valid with download_id")
	case p.Encoding != "":
		return nil, invalidUpload("encoding is only valid with download_id")
	}
	id, s, rpcErr := h.openSnapshot(path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	digest, hashed, err := hashPinned(ctx, s)
	if err != nil {
		h.closeSnapshotLocked(id, s)
		if ctx.Err() != nil {
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "file download was canceled"}
		}
		return nil, osErrorToRPCError(err)
	}
	downloadAfterHash()
	// The change check comes first: a file truncated during hashing is a
	// concurrent modification, not an unreliable size.
	if changed, err := s.changed(); err != nil {
		h.closeSnapshotLocked(id, s)
		return nil, osErrorToRPCError(err)
	} else if changed {
		h.closeSnapshotLocked(id, s)
		return nil, snapshotChanged(path)
	}
	if hashed != s.size {
		h.closeSnapshotLocked(id, s)
		return nil, unreliableSize(path)
	}
	s.sha256 = digest
	s.lastUsed = snapshotNow()
	return newFileDownloadResult(id, s), nil
}

// hashPinned hashes the snapshot's file in blocks so a cancelled call stops
// reading. The caller holds s.mu.
func hashPinned(ctx context.Context, s *snapshot) (string, int64, error) {
	hasher := sha256.New()
	src := io.NewSectionReader(s.file, 0, s.size)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		n, err := io.CopyN(hasher, src, downloadHashBlockBytes)
		total += n
		if err == io.EOF {
			return hex.EncodeToString(hasher.Sum(nil)), total, nil
		}
		if err != nil {
			return "", 0, err
		}
	}
}

// downloadChunk serves one chunk of a pinned snapshot. wantArchive says which
// tool the caller is: a directory download and a file download must not read
// each other's download_id.
func (h *FileHandlers) downloadChunk(path string, p FileDownloadParams, wantArchive bool) (any, *proto.RPCError) {
	encoding := p.Encoding
	switch encoding {
	case "":
		encoding = downloadEncodingIdentity
	case downloadEncodingIdentity, downloadEncodingGzip:
	default:
		return nil, invalidUpload("encoding must be %q or %q, got %q", downloadEncodingIdentity, downloadEncodingGzip, p.Encoding)
	}
	maxBytes := proto.MaxFileDownloadChunkBytes
	if p.MaxBytes != nil {
		maxBytes = *p.MaxBytes
		if maxBytes < 1 || maxBytes > proto.MaxFileDownloadChunkBytes {
			return nil, invalidUpload("max_bytes must be between 1 and %d, got %d", proto.MaxFileDownloadChunkBytes, maxBytes)
		}
	}
	var offset int64
	if p.Offset != nil {
		offset = *p.Offset
		if offset < 0 {
			return nil, invalidUpload("offset must not be negative, got %d", offset)
		}
	}

	s := h.lookupSnapshot(p.DownloadID)
	if s == nil {
		return nil, snapshotExpired()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, snapshotExpired()
	}
	if s.sha256 == "" {
		if wantArchive {
			return nil, invalidUpload("download_id was not opened by directory_download")
		}
		return nil, invalidUpload("download_id was not opened by file_download")
	}
	if s.archive != wantArchive {
		if wantArchive {
			return nil, invalidUpload("download_id was opened by file_download")
		}
		return nil, invalidUpload("download_id was opened by directory_download")
	}
	if s.path != path {
		return nil, invalidUpload("download_id was opened for %s, not %s", s.path, path)
	}
	if offset > s.size {
		return nil, invalidUpload("offset %d exceeds file size %d", offset, s.size)
	}

	data, rpcErr := h.readDownloadRange(p.DownloadID, s, offset, maxBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	chunk := FileDownloadChunk{
		Offset:      offset,
		Length:      int64(len(data)),
		Encoding:    downloadEncodingIdentity,
		ChunkSHA256: digestHex(data),
		HasMore:     offset+int64(len(data)) < s.size,
	}
	payload := data
	if encoding == downloadEncodingGzip {
		if packed, err := gzipBytes(data); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("gzip: %v", err)}
		} else if len(packed) < len(data) {
			payload, chunk.Encoding = packed, downloadEncodingGzip
		}
	}
	chunk.ContentBase64 = base64.StdEncoding.EncodeToString(payload)

	res := newFileDownloadResult(p.DownloadID, s)
	res.Chunk = &chunk
	if chunk.HasMore {
		s.lastUsed = snapshotNow()
	} else {
		h.closeSnapshotLocked(p.DownloadID, s)
	}
	return res, nil
}

// readDownloadRange reads from the pinned handle, failing with
// snapshot_changed when size or mtime differ before or after the read. The
// caller holds s.mu.
func (h *FileHandlers) readDownloadRange(id string, s *snapshot, offset, maxBytes int64) ([]byte, *proto.RPCError) {
	if changed, err := s.changed(); err != nil {
		return nil, osErrorToRPCError(err)
	} else if changed {
		h.closeSnapshotLocked(id, s)
		return nil, snapshotChanged(s.path)
	}
	data, rpcErr := readRange(s.file, s.size, offset, &maxBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if int64(len(data)) != min(maxBytes, s.size-offset) {
		h.closeSnapshotLocked(id, s)
		return nil, unreliableSize(s.path)
	}
	// The second check catches a modification that landed during the read.
	if changed, err := s.changed(); err != nil {
		return nil, osErrorToRPCError(err)
	} else if changed {
		h.closeSnapshotLocked(id, s)
		return nil, snapshotChanged(s.path)
	}
	return data, nil
}

func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
