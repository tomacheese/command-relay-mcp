package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

// uploadIdleTTL is how long a registered upload temp file may sit untouched
// before a later upload into the same directory deletes it.
const uploadIdleTTL = 24 * time.Hour

var uploadIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type FileUploadParams struct {
	Path     string `json:"path"`
	UploadID string `json:"upload_id"`
	// Offset is a pointer so an omitted offset can mean "report state only".
	Offset              *int64 `json:"offset,omitempty"`
	ContentBase64       string `json:"content_base64"`
	ExpectedChunkSHA256 string `json:"expected_chunk_sha256,omitempty"`
	Commit              bool   `json:"commit,omitempty"`
	// ExpectedSHA256 is the hex SHA-256 of the complete file and needs Commit.
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
}

// FileUploadResult.SHA256 covers the whole temp file and is only computed for
// a state query and on commit, so a large upload does not rehash per chunk.
type FileUploadResult struct {
	Received    int64  `json:"received"`
	ChunkSHA256 string `json:"chunk_sha256"`
	SHA256      string `json:"sha256,omitempty"`
	Committed   bool   `json:"committed"`
}

// uploadLock serializes calls for one temp file. refs counts holders and
// waiters so the map entry can be dropped once nobody uses it.
type uploadLock struct {
	mu   sync.Mutex
	refs int
}

func (h *FileHandlers) lockUpload(path string) func() {
	h.uploadMu.Lock()
	if h.uploadLocks == nil {
		h.uploadLocks = make(map[string]*uploadLock)
	}
	l := h.uploadLocks[path]
	if l == nil {
		l = &uploadLock{}
		h.uploadLocks[path] = l
	}
	l.refs++
	h.uploadMu.Unlock()
	l.mu.Lock()
	return func() { h.releaseUpload(path, l) }
}

// tryLockUpload fails when another call holds or waits for path.
func (h *FileHandlers) tryLockUpload(path string) (func(), bool) {
	h.uploadMu.Lock()
	if h.uploadLocks == nil {
		h.uploadLocks = make(map[string]*uploadLock)
	}
	if _, busy := h.uploadLocks[path]; busy {
		h.uploadMu.Unlock()
		return nil, false
	}
	l := &uploadLock{refs: 1}
	l.mu.Lock()
	h.uploadLocks[path] = l
	h.uploadMu.Unlock()
	return func() { h.releaseUpload(path, l) }, true
}

func (h *FileHandlers) releaseUpload(path string, l *uploadLock) {
	l.mu.Unlock()
	h.uploadMu.Lock()
	if l.refs--; l.refs == 0 {
		delete(h.uploadLocks, path)
	}
	h.uploadMu.Unlock()
}

func invalidUpload(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

func parseHexDigest(field, value string) (string, *proto.RPCError) {
	lower := strings.ToLower(value)
	if decoded, err := hex.DecodeString(lower); err != nil || len(decoded) != sha256.Size {
		return "", invalidUpload("%s must be 64 hex characters", field)
	}
	return lower, nil
}

// uploadTempPath is the temp file for one upload, next to target so the commit
// rename stays on one filesystem.
func uploadTempPath(target, uploadID string) string {
	dir, base := filepath.Split(target)
	if runes := []rune(base); len(runes) > maxTempNameBaseRunes {
		base = string(runes[:maxTempNameBaseRunes])
	}
	return filepath.Join(dir, "."+base+".upload-"+uploadID)
}

// registerUploadTemp records a temp file this process created or resumed. The
// sweep deletes only registered files, so a lookalike file is never removed.
func (h *FileHandlers) registerUploadTemp(path string) {
	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()
	if h.uploadTemps == nil {
		h.uploadTemps = make(map[string]struct{})
	}
	h.uploadTemps[path] = struct{}{}
}

func (h *FileHandlers) unregisterUploadTemp(path string) {
	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()
	delete(h.uploadTemps, path)
}

func (h *FileHandlers) registeredUploadTemps(dir string) []string {
	h.uploadMu.Lock()
	defer h.uploadMu.Unlock()
	var paths []string
	for path := range h.uploadTemps {
		if filepath.Dir(path) == dir {
			paths = append(paths, path)
		}
	}
	return paths
}

// sweepUploads deletes idle upload temp files in dir that this process
// registered. It is best effort and skips a file another call is working on.
func (h *FileHandlers) sweepUploads(dir string) {
	cutoff := time.Now().Add(-uploadIdleTTL)
	for _, path := range h.registeredUploadTemps(dir) {
		unlock, ok := h.tryLockUpload(path)
		if !ok {
			continue
		}
		info, err := os.Lstat(path)
		switch {
		case os.IsNotExist(err):
			h.unregisterUploadTemp(path)
		case err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff):
			if os.Remove(path) == nil {
				h.unregisterUploadTemp(path)
				log.Printf("agent: swept idle upload temp file %q", path)
			}
		}
		unlock()
	}
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// uploadSpec is what differs between file.upload and archive.upload; the
// chunk, resume and state-query behavior is shared in uploadCore.
type uploadSpec struct {
	// resolve validates the destination and returns the path the temp file is
	// placed next to. It runs on every call, after the parameter and chunk
	// checks and before any file is touched.
	resolve func() (target string, rpcErr *proto.RPCError)
	// createTemp creates the empty temp file of a new upload.
	createTemp func(target, temp string) *proto.RPCError
	// commit runs after the core hashed the temp file and verified
	// expected_sha256. It owns the temp file's fate on failure: a failed
	// commit leaves it in place unless commit deleted and unregistered it.
	commit func(ctx context.Context, target, temp string) *proto.RPCError
}

// Upload implements file.upload: one chunk of a resumable upload, a commit, or
// a state query. The destination is only touched by the final rename.
func (h *FileHandlers) Upload(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileUploadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidUpload("%s", err.Error())
	}
	res, rpcErr := h.uploadCore(ctx, p, uploadSpec{
		resolve: func() (string, *proto.RPCError) {
			path, rpcErr := validatePath(p.Path)
			if rpcErr != nil {
				return "", rpcErr
			}
			target, regular, rpcErr := atomicWriteTarget(path)
			if rpcErr != nil {
				return "", rpcErr
			}
			if !regular {
				return "", invalidUpload("upload destination %s must be a regular file or not exist", path)
			}
			return target, nil
		},
		createTemp: createUploadTemp,
		commit:     commitFileUpload,
	})
	if rpcErr != nil {
		return nil, rpcErr
	}
	return res, nil
}

// commitFileUpload gives the temp file the target's permission bits and
// renames it over the target.
func commitFileUpload(ctx context.Context, target, temp string) *proto.RPCError {
	if info, err := os.Stat(target); err == nil {
		if err := os.Chmod(temp, info.Mode().Perm()); err != nil {
			return osErrorToRPCError(err)
		}
	}
	if err := renameFile(temp, target); err != nil {
		return osErrorToRPCError(err)
	}
	return nil
}

func (h *FileHandlers) uploadCore(ctx context.Context, p FileUploadParams, spec uploadSpec) (FileUploadResult, *proto.RPCError) {
	if !uploadIDPattern.MatchString(p.UploadID) {
		return FileUploadResult{}, invalidUpload("upload_id must match %s", uploadIDPattern)
	}
	if p.Offset == nil {
		if p.ContentBase64 != "" || p.Commit || p.ExpectedChunkSHA256 != "" || p.ExpectedSHA256 != "" {
			return FileUploadResult{}, invalidUpload("offset is required when content_base64, commit or an expected checksum is given")
		}
	} else if *p.Offset < 0 {
		return FileUploadResult{}, invalidUpload("offset must not be negative")
	}
	if p.ExpectedSHA256 != "" && !p.Commit {
		return FileUploadResult{}, invalidUpload("expected_sha256 requires commit")
	}
	var expectedChunk, expectedFile string
	var rpcErr *proto.RPCError
	if p.ExpectedChunkSHA256 != "" {
		if expectedChunk, rpcErr = parseHexDigest("expected_chunk_sha256", p.ExpectedChunkSHA256); rpcErr != nil {
			return FileUploadResult{}, rpcErr
		}
	}
	if p.ExpectedSHA256 != "" {
		if expectedFile, rpcErr = parseHexDigest("expected_sha256", p.ExpectedSHA256); rpcErr != nil {
			return FileUploadResult{}, rpcErr
		}
	}
	data, err := base64.StdEncoding.DecodeString(p.ContentBase64)
	if err != nil {
		return FileUploadResult{}, invalidUpload("content_base64: %s", err.Error())
	}
	if int64(len(data)) > proto.MaxFileUploadChunkBytes {
		return FileUploadResult{}, invalidUpload("chunk of %d bytes exceeds the %d byte limit", len(data), proto.MaxFileUploadChunkBytes)
	}
	chunkSum := digestHex(data)
	if expectedChunk != "" && chunkSum != expectedChunk {
		return FileUploadResult{}, checksumMismatch(expectedChunk, chunkSum)
	}
	target, rpcErr := spec.resolve()
	if rpcErr != nil {
		return FileUploadResult{}, rpcErr
	}

	h.sweepUploads(filepath.Dir(target))
	temp := uploadTempPath(target, p.UploadID)
	unlock := h.lockUpload(temp)
	defer unlock()

	info, err := os.Lstat(temp)
	switch {
	case err == nil && !info.Mode().IsRegular():
		return FileUploadResult{}, invalidUpload("upload temp file %s is not a regular file", temp)
	case err != nil && !os.IsNotExist(err):
		return FileUploadResult{}, osErrorToRPCError(err)
	}
	exists := err == nil
	var received int64
	if exists {
		received = info.Size()
	}

	if p.Offset == nil {
		res := FileUploadResult{Received: received, ChunkSHA256: chunkSum, SHA256: digestHex(nil)}
		if exists {
			if res.SHA256, err = hashFile(temp); err != nil {
				return FileUploadResult{}, osErrorToRPCError(err)
			}
		}
		return res, nil
	}

	offset := *p.Offset
	switch {
	case !exists && offset > 0:
		return FileUploadResult{}, invalidUpload("unknown upload")
	case !exists:
		if rpcErr := spec.createTemp(target, temp); rpcErr != nil {
			return FileUploadResult{}, rpcErr
		}
	case offset == received:
	case offset < received:
		if rpcErr := checkAppliedChunk(temp, offset, data, received); rpcErr != nil {
			return FileUploadResult{}, rpcErr
		}
	default:
		return FileUploadResult{}, offsetMismatch(received)
	}
	h.registerUploadTemp(temp)
	if offset == received && len(data) > 0 {
		if rpcErr := appendUploadChunk(temp, data, received); rpcErr != nil {
			return FileUploadResult{}, rpcErr
		}
		received += int64(len(data))
	}

	res := FileUploadResult{Received: received, ChunkSHA256: chunkSum}
	if !p.Commit {
		return res, nil
	}
	if res.SHA256, err = hashFile(temp); err != nil {
		return FileUploadResult{}, osErrorToRPCError(err)
	}
	if expectedFile != "" && res.SHA256 != expectedFile {
		return FileUploadResult{}, checksumMismatch(expectedFile, res.SHA256)
	}
	if rpcErr := spec.commit(ctx, target, temp); rpcErr != nil {
		return FileUploadResult{}, rpcErr
	}
	h.unregisterUploadTemp(temp)
	res.Committed = true
	return res, nil
}

func offsetMismatch(received int64) *proto.RPCError {
	return invalidUpload("offset_mismatch: upload has %d bytes", received)
}

// createUploadTemp starts an upload. An existing target's content must not be
// exposed through a looser temp file, so the temp file is 0o600 then; the
// target's permission bits are applied at commit.
func createUploadTemp(target, temp string) *proto.RPCError {
	if rpcErr := probeWritable(target); rpcErr != nil {
		return rpcErr
	}
	mode := os.FileMode(0o644)
	if _, err := os.Stat(target); err == nil {
		mode = 0o600
	}
	return createEmptyTemp(target, temp, mode)
}

func createEmptyTemp(target, temp string, mode os.FileMode) *proto.RPCError {
	f, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		rpcErr := osErrorToRPCError(err)
		rpcErr.Message = "cannot create an upload file in directory " + filepath.Dir(target) + ": " + rpcErr.Message
		return rpcErr
	}
	if err := f.Close(); err != nil {
		return osErrorToRPCError(err)
	}
	return nil
}

// checkAppliedChunk accepts a retried chunk only when the bytes already in the
// temp file are identical, so a retry can never change the upload.
func checkAppliedChunk(temp string, offset int64, data []byte, received int64) *proto.RPCError {
	if offset+int64(len(data)) > received {
		return offsetMismatch(received)
	}
	f, err := os.Open(temp)
	if err != nil {
		return osErrorToRPCError(err)
	}
	defer f.Close()
	existing := make([]byte, len(data))
	if _, err := f.ReadAt(existing, offset); err != nil && !(err == io.EOF && len(data) == 0) {
		return osErrorToRPCError(err)
	}
	if !bytes.Equal(existing, data) {
		return offsetMismatch(received)
	}
	return nil
}

// appendUploadChunk appends and fsyncs data. A failed append is truncated back
// so received keeps matching the file size.
func appendUploadChunk(temp string, data []byte, received int64) *proto.RPCError {
	// WriteAt instead of O_APPEND: on Windows an append-only handle cannot
	// truncate or flush.
	f, err := os.OpenFile(temp, os.O_WRONLY, 0)
	if err != nil {
		return osErrorToRPCError(err)
	}
	if _, err := f.WriteAt(data, received); err != nil {
		f.Truncate(received)
		f.Close()
		return osErrorToRPCError(err)
	}
	if err := f.Sync(); err != nil {
		f.Truncate(received)
		f.Close()
		return osErrorToRPCError(err)
	}
	if err := f.Close(); err != nil {
		return osErrorToRPCError(err)
	}
	return nil
}
