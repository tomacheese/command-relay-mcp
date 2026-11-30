package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

// FileHandlers implements the Filesystem API. Filesystem operations are not
// recorded in HistoryStore, which only tracks command/process executions. The
// zero value is ready to use; the fields below hold the in-memory state of
// concurrent uploads and read snapshots.
type FileHandlers struct {
	uploadMu    sync.Mutex
	uploadLocks map[string]*uploadLock
	// uploadTemps holds the temp files this process created or resumed; the
	// upload sweep deletes nothing else.
	uploadTemps map[string]struct{}

	snapMu    sync.Mutex
	snapshots map[string]*snapshot
}

func NewFileHandlers() *FileHandlers { return &FileHandlers{} }

// validatePath rejects malformed-input cases (empty path, NUL byte) and
// resolves the rest through filepath.Clean/Abs so a ".." segment is
// interpreted the same way the OS interprets it, rather than trusted
// string concatenation. The Agent does not fence off any part of the host
// filesystem — this is a robustness fix, not an access-control boundary.
func validatePath(path string) (string, *proto.RPCError) {
	if path == "" {
		return "", &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "path must not be empty"}
	}
	if strings.ContainsRune(path, 0) {
		return "", &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "path must not contain a NUL byte"}
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	return abs, nil
}

// osErrorToRPCError maps a filesystem os.Error onto the existing
// protocol error codes: no filesystem-specific code exists, so a
// missing file/parent is treated as a bad request (the caller
// referenced a path that does not exist) and a permission failure as
// permission_denied.
func osErrorToRPCError(err error) *proto.RPCError {
	switch {
	case os.IsNotExist(err):
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	case os.IsPermission(err):
		return &proto.RPCError{Code: proto.ErrPermissionDenied, Message: err.Error()}
	default:
		return &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
}

type FileReadParams struct {
	Path string `json:"path"`
	// Offset and MaxBytes are pointers so an explicit max_bytes of 0 is
	// rejected instead of being read as "omitted".
	Offset   *int64 `json:"offset,omitempty"`
	MaxBytes *int64 `json:"max_bytes,omitempty"`
	// Snapshot starts a snapshot at this read; SnapshotID continues one. They
	// are mutually exclusive.
	Snapshot   bool   `json:"snapshot,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// FileReadResult.Size is the total file size, not the returned length.
// Offset and HasMore are always serialized so their presence identifies an
// Agent that understands ranged reads.
type FileReadResult struct {
	ContentBase64 string `json:"content_base64"`
	Size          int64  `json:"size"`
	Offset        int64  `json:"offset"`
	HasMore       bool   `json:"has_more"`
	// ChunkSHA256 covers the returned bytes. SnapshotID is set on snapshot
	// reads, and SHA256 (the whole file) only on the read that ends one.
	ChunkSHA256 string `json:"chunk_sha256"`
	SnapshotID  string `json:"snapshot_id,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
}

// Read implements file.read.
func (h *FileHandlers) Read(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileReadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	if p.Snapshot && p.SnapshotID != "" {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "snapshot and snapshot_id are mutually exclusive"}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if p.Snapshot || p.SnapshotID != "" {
		return h.readWithSnapshot(path, p)
	}
	file, err := openForRead(path)
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	defer file.Close()
	var offset int64
	if p.Offset != nil {
		offset = *p.Offset
	}
	data, size, rpcErr := readOpenedFile(file, offset, p.MaxBytes)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return FileReadResult{
		ContentBase64: base64.StdEncoding.EncodeToString(data),
		Size:          size,
		Offset:        offset,
		HasMore:       offset+int64(len(data)) < size,
		ChunkSHA256:   digestHex(data),
	}, nil
}

// readOpenedFile returns the requested range of an opened regular file and
// the file's total size as seen by fstat.
func readOpenedFile(file *os.File, offset int64, maxBytes *int64) ([]byte, int64, *proto.RPCError) {
	info, err := file.Stat()
	if err != nil {
		return nil, 0, osErrorToRPCError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "file.read only supports regular files"}
	}
	if info.Size() == 0 {
		return readUnsized(file, offset, maxBytes)
	}
	data, rpcErr := readRange(file, info.Size(), offset, maxBytes)
	size := info.Size()
	// A short read means EOF before the fstat size (sysfs reports 4096 for
	// shorter content), so the stat size would keep has_more true forever.
	if end := offset + int64(len(data)); rpcErr == nil && end < size && (maxBytes == nil || int64(len(data)) < *maxBytes) {
		size = end
	}
	return data, size, rpcErr
}

// readUnsized handles regular files whose fstat size is 0 but that still
// produce content (procfs). The returned size is what was actually read, plus
// the one probe byte when more remains, so has_more stays accurate.
func readUnsized(src io.ReaderAt, offset int64, maxBytes *int64) ([]byte, int64, *proto.RPCError) {
	if rpcErr := checkRangeArgs(offset, maxBytes); rpcErr != nil {
		return nil, 0, rpcErr
	}
	limit := int64(proto.MaxFileReadBytes)
	if maxBytes != nil {
		limit = *maxBytes
	}
	data, err := io.ReadAll(io.NewSectionReader(src, offset, limit+1))
	if err != nil {
		return nil, 0, osErrorToRPCError(err)
	}
	size := offset + int64(len(data))
	if int64(len(data)) > limit {
		if maxBytes == nil {
			return nil, 0, &proto.RPCError{Code: proto.ErrFileTooLarge, Message: fmt.Sprintf("content from offset %d exceeds the %d byte limit; pass max_bytes to read a range", offset, proto.MaxFileReadBytes)}
		}
		data = data[:limit]
	}
	return data, size, nil
}

func checkRangeArgs(offset int64, maxBytes *int64) *proto.RPCError {
	if offset < 0 {
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "offset must not be negative"}
	}
	if maxBytes != nil && (*maxBytes < 1 || *maxBytes > proto.MaxFileReadBytes) {
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("max_bytes must be between 1 and %d", proto.MaxFileReadBytes)}
	}
	return nil
}

// readRange reads from offset to the end of the file, or at most maxBytes
// when given. Without maxBytes the remainder must fit in
// proto.MaxFileReadBytes, so a caller never receives a partial file it did
// not ask for. The read is bounded by size even if the file grows meanwhile.
func readRange(src io.ReaderAt, size, offset int64, maxBytes *int64) ([]byte, *proto.RPCError) {
	if rpcErr := checkRangeArgs(offset, maxBytes); rpcErr != nil {
		return nil, rpcErr
	}
	if offset > size {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("offset %d exceeds file size %d", offset, size)}
	}
	length := size - offset
	if maxBytes == nil {
		if length > proto.MaxFileReadBytes {
			return nil, &proto.RPCError{Code: proto.ErrFileTooLarge, Message: fmt.Sprintf("%d bytes from offset %d exceed the %d byte limit; pass max_bytes to read a range", length, offset, proto.MaxFileReadBytes)}
		}
	} else if *maxBytes < length {
		length = *maxBytes
	}
	data, err := io.ReadAll(io.NewSectionReader(src, offset, length))
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	return data, nil
}

type FileStatParams struct {
	Path string `json:"path"`
}

type FileStatResult struct {
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
	IsDir   bool   `json:"is_dir"`
}

// Stat implements file.stat.
func (h *FileHandlers) Stat(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileStatParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	return FileStatResult{
		Size: info.Size(), Mode: info.Mode().String(),
		ModTime: info.ModTime().UTC().Format(time.RFC3339), IsDir: info.IsDir(),
	}, nil
}

type FileListParams struct {
	Path string `json:"path"`
}

type FileEntry struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
	IsDir   bool   `json:"is_dir"`
}

type FileListResult struct {
	Entries []FileEntry `json:"entries"`
}

// List implements file.list.
func (h *FileHandlers) List(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileListParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	out := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue // entry vanished between readdir and stat; skip rather than fail the whole listing
		}
		out = append(out, FileEntry{
			Name: e.Name(), Size: info.Size(), Mode: info.Mode().String(),
			ModTime: info.ModTime().UTC().Format(time.RFC3339), IsDir: e.IsDir(),
		})
	}
	return FileListResult{Entries: out}, nil
}

type FileWriteParams struct {
	Path          string `json:"path"`
	ContentBase64 string `json:"content_base64"`
	// Mode is "" or "truncate" (default) or "append"; any other value
	// is rejected rather than silently defaulting to truncate.
	Mode string `json:"mode,omitempty"`
	// ExpectedSHA256 is the hex SHA-256 of the decoded content. It is not
	// supported with append mode, where the file's final content differs
	// from the appended chunk.
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// renameFile is a test seam for injecting a rename failure.
var renameFile = os.Rename

// Write implements file.write. Truncate mode replaces a regular file
// atomically through a temp file and rename; append mode and non-regular
// targets are written in place.
func (h *FileHandlers) Write(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileWriteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	switch p.Mode {
	case "", "truncate", "append":
	default:
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: `mode must be "truncate" or "append"`}
	}
	expected := strings.ToLower(p.ExpectedSHA256)
	if p.ExpectedSHA256 != "" {
		if p.Mode == "append" {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "expected_sha256 is not supported with mode append"}
		}
		if decoded, err := hex.DecodeString(expected); err != nil || len(decoded) != sha256.Size {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "expected_sha256 must be 64 hex characters"}
		}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	data, err := base64.StdEncoding.DecodeString(p.ContentBase64)
	if err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "content_base64: " + err.Error()}
	}
	if p.Mode == "append" {
		return struct{}{}, writeInPlace(path, data, os.O_WRONLY|os.O_CREATE|os.O_APPEND)
	}
	target, atomic, rpcErr := atomicWriteTarget(path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if atomic {
		return struct{}{}, writeAtomic(target, data, expected)
	}
	if expected != "" {
		if got := digestHex(data); got != expected {
			return nil, checksumMismatch(expected, got)
		}
	}
	return struct{}{}, writeInPlace(path, data, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
}

func digestHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func checksumMismatch(expected, got string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrChecksumMismatch, Message: fmt.Sprintf("expected sha256 %s, got %s", expected, got)}
}

// atomicWriteTarget returns the path to replace atomically. A symlink is
// followed so the link itself survives. Anything that is not a regular file
// (a device, a FIFO, a directory, a dangling symlink) is written in place:
// renaming over a device node would replace it with a regular file.
func atomicWriteTarget(path string) (string, bool, *proto.RPCError) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return path, true, nil
	}
	if err != nil {
		return "", false, osErrorToRPCError(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", false, nil
		}
		path = resolved
		if info, err = os.Stat(path); err != nil {
			return "", false, nil
		}
	}
	return path, info.Mode().IsRegular(), nil
}

// writeInPlace opens path directly. Close()'s error is checked, not
// deferred-and-ignored: on some filesystems (e.g. NFS, or a disk-quota
// failure) a successful Write() can still be discarded until Close(), so
// the caller must not see success unless Close() also succeeded.
func writeInPlace(path string, data []byte, flags int) *proto.RPCError {
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return osErrorToRPCError(err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return osErrorToRPCError(err)
	}
	if err := f.Close(); err != nil {
		return osErrorToRPCError(err)
	}
	return nil
}

const maxTempNameBaseRunes = 64

func createTempSibling(target string) (*os.File, *proto.RPCError) {
	dir, base := filepath.Split(target)
	if runes := []rune(base); len(runes) > maxTempNameBaseRunes {
		base = string(runes[:maxTempNameBaseRunes])
	}
	for attempt := 0; attempt < 10; attempt++ {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
		}
		f, err := os.OpenFile(filepath.Join(dir, "."+base+".tmp-"+hex.EncodeToString(suffix)), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			rpcErr := osErrorToRPCError(err)
			rpcErr.Message = "cannot create a temporary file in directory " + filepath.Dir(target) + ": " + rpcErr.Message
			return nil, rpcErr
		}
		return f, nil
	}
	return nil, &proto.RPCError{Code: proto.ErrInternal, Message: "cannot choose an unused temporary file name in directory " + filepath.Dir(target)}
}

// probeWritable refuses an existing target the caller could not write in
// place. Rename ignores the target's own permissions, so without the probe an
// atomic replacement would silently overwrite a read-only file.
func probeWritable(target string) *proto.RPCError {
	if _, err := os.Stat(target); err != nil {
		return nil
	}
	probe, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return osErrorToRPCError(err)
	}
	probe.Close()
	return nil
}

// writeAtomic writes data to a synced temp file next to target and renames
// it into place, so target is either its previous content or the complete
// new content. An existing target's permission bits are kept; a new file
// gets 0o644 through the process umask as an in-place create would.
func writeAtomic(target string, data []byte, expected string) *proto.RPCError {
	if rpcErr := probeWritable(target); rpcErr != nil {
		return rpcErr
	}
	tmp, rpcErr := createTempSibling(target)
	if rpcErr != nil {
		return rpcErr
	}
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()

	if info, err := os.Stat(target); err == nil {
		if err := tmp.Chmod(info.Mode().Perm()); err != nil {
			return osErrorToRPCError(err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		return osErrorToRPCError(err)
	}
	if err := tmp.Sync(); err != nil {
		return osErrorToRPCError(err)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return osErrorToRPCError(err)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, tmp); err != nil {
		return osErrorToRPCError(err)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); expected != "" && got != expected {
		return checksumMismatch(expected, got)
	}
	if err := tmp.Close(); err != nil {
		return osErrorToRPCError(err)
	}
	if err := renameFile(tmp.Name(), target); err != nil {
		return osErrorToRPCError(err)
	}
	committed = true
	return nil
}

type FileMoveParams struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Move implements file.move.
func (h *FileHandlers) Move(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileMoveParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	from, rpcErr := validatePath(p.From)
	if rpcErr != nil {
		return nil, rpcErr
	}
	to, rpcErr := validatePath(p.To)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := os.Rename(from, to); err != nil {
		return nil, osErrorToRPCError(err)
	}
	return struct{}{}, nil
}

type FileDeleteParams struct {
	Path string `json:"path"`
}

// Delete implements file.delete.
func (h *FileHandlers) Delete(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileDeleteParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := os.Remove(path); err != nil {
		return nil, osErrorToRPCError(err)
	}
	return struct{}{}, nil
}

type DirectoryCreateParams struct {
	Path      string `json:"path"`
	Recursive bool   `json:"recursive,omitempty"`
}

// CreateDirectory implements directory.create. Non-recursive by
// default (mkdir semantics, not mkdir -p) — the smaller, more
// predictable default.
func (h *FileHandlers) CreateDirectory(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p DirectoryCreateParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	var err error
	if p.Recursive {
		err = os.MkdirAll(path, 0o755)
	} else {
		err = os.Mkdir(path, 0o755)
	}
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	return struct{}{}, nil
}
