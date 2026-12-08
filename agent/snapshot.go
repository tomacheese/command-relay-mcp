package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"os"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	snapshotIdleTTL = 5 * time.Minute
	maxSnapshots    = 16
)

// snapshotNow is a test seam for the idle clock.
var snapshotNow = time.Now

// snapshot pins one open file for a multi-call download. The size and mtime
// seen at open time are the version every later read must still observe.
type snapshot struct {
	mu       sync.Mutex
	file     *os.File
	path     string
	size     int64
	mtime    time.Time
	lastUsed time.Time
	closed   bool
	// sha256 is the whole-file digest taken when file.download or
	// directory.download opened the snapshot; it is empty for snapshots opened
	// by file.read.
	sha256 string
	// archive marks a directory.download snapshot, whose file is a temporary
	// archive; cleanup removes that archive once the handle is closed.
	archive bool
	cleanup func()
}

// changed reports whether the file no longer matches the opened version.
func (s *snapshot) changed() (bool, error) {
	info, err := s.file.Stat()
	if err != nil {
		return false, err
	}
	return info.Size() != s.size || !info.ModTime().Equal(s.mtime), nil
}

// unreliableSize rejects files such as procfs and sysfs entries, whose fstat
// size does not match their content, so a snapshot cannot hash or page them.
func unreliableSize(path string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: path + " has a size that does not match its content and cannot be snapshotted; read it without snapshot"}
}

// releaseSnapshotLocked closes the handle and then runs cleanup, once: a
// temporary archive cannot be deleted while it is open on Windows. The caller
// holds s.mu.
func releaseSnapshotLocked(s *snapshot) {
	if s.closed {
		return
	}
	s.closed = true
	s.file.Close()
	if s.cleanup != nil {
		s.cleanup()
	}
}

// closeSnapshotLocked releases the handle and drops the table entry.
// The caller holds s.mu.
func (h *FileHandlers) closeSnapshotLocked(id string, s *snapshot) {
	if s.closed {
		return
	}
	releaseSnapshotLocked(s)
	h.snapMu.Lock()
	delete(h.snapshots, id)
	h.snapMu.Unlock()
}

// sweepSnapshotsLocked closes idle snapshots, skipping one a read is using.
// The caller holds h.snapMu.
func (h *FileHandlers) sweepSnapshotsLocked() {
	cutoff := snapshotNow().Add(-snapshotIdleTTL)
	for id, s := range h.snapshots {
		if !s.mu.TryLock() {
			continue
		}
		if s.lastUsed.Before(cutoff) {
			releaseSnapshotLocked(s)
			delete(h.snapshots, id)
		}
		s.mu.Unlock()
	}
}

func snapshotExpired() *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrSnapshotExpired, Message: "snapshot is unknown, expired or already closed"}
}

func snapshotChanged(path string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrSnapshotChanged, Message: path + " was modified after the snapshot was taken"}
}

// openSnapshot opens path for a snapshot and registers it.
func (h *FileHandlers) openSnapshot(path string) (string, *snapshot, *proto.RPCError) {
	file, err := openForRead(path)
	if err != nil {
		return "", nil, osErrorToRPCError(err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return "", nil, osErrorToRPCError(err)
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return "", nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "file.read only supports regular files"}
	}
	if info.Size() == 0 {
		var probe [1]byte
		if n, _ := file.ReadAt(probe[:], 0); n > 0 {
			file.Close()
			return "", nil, unreliableSize(path)
		}
	}
	return h.registerSnapshot(file, path, info, "", false, nil)
}

func tooManySnapshots() *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "too many open snapshots"}
}

// snapshotSlotAvailable lets directory.download fail before it spends a pack
// on a full table. It is advisory: registerSnapshot re-checks under the lock.
func (h *FileHandlers) snapshotSlotAvailable() bool {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	h.sweepSnapshotsLocked()
	return len(h.snapshots) < maxSnapshots
}

// registerSnapshot adds an already opened file to the table. On any error it
// closes file but never runs cleanup: the caller owns what cleanup would
// remove.
func (h *FileHandlers) registerSnapshot(file *os.File, path string, info os.FileInfo, sha256 string, archive bool, cleanup func()) (string, *snapshot, *proto.RPCError) {
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		file.Close()
		return "", nil, &proto.RPCError{Code: proto.ErrInternal, Message: err.Error()}
	}
	id := hex.EncodeToString(idBytes)
	s := &snapshot{file: file, path: path, size: info.Size(), mtime: info.ModTime(), lastUsed: snapshotNow(), sha256: sha256, archive: archive, cleanup: cleanup}

	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	h.sweepSnapshotsLocked()
	if len(h.snapshots) >= maxSnapshots {
		file.Close()
		return "", nil, tooManySnapshots()
	}
	if h.snapshots == nil {
		h.snapshots = make(map[string]*snapshot)
	}
	h.snapshots[id] = s
	return id, s, nil
}

func (h *FileHandlers) lookupSnapshot(id string) *snapshot {
	h.snapMu.Lock()
	defer h.snapMu.Unlock()
	h.sweepSnapshotsLocked()
	return h.snapshots[id]
}

// readSnapshot serves a ranged read from the snapshot's pinned handle and
// closes the snapshot when the read reaches the end of the file. The caller
// holds s.mu.
func (h *FileHandlers) readSnapshot(id string, s *snapshot, offset int64, maxBytes *int64) (FileReadResult, *proto.RPCError) {
	if s.closed {
		return FileReadResult{}, snapshotExpired()
	}
	if changed, err := s.changed(); err != nil {
		return FileReadResult{}, osErrorToRPCError(err)
	} else if changed {
		h.closeSnapshotLocked(id, s)
		return FileReadResult{}, snapshotChanged(s.path)
	}
	data, rpcErr := readRange(s.file, s.size, offset, maxBytes)
	if rpcErr != nil {
		return FileReadResult{}, rpcErr
	}
	want := s.size - offset
	if maxBytes != nil && *maxBytes < want {
		want = *maxBytes
	}
	if int64(len(data)) != want {
		h.closeSnapshotLocked(id, s)
		return FileReadResult{}, unreliableSize(s.path)
	}
	res := FileReadResult{
		ContentBase64: base64.StdEncoding.EncodeToString(data),
		Size:          s.size,
		Offset:        offset,
		HasMore:       offset+int64(len(data)) < s.size,
		ChunkSHA256:   digestHex(data),
		SnapshotID:    id,
	}
	if !res.HasMore {
		hasher := sha256.New()
		if _, err := io.Copy(hasher, io.NewSectionReader(s.file, 0, s.size)); err != nil {
			return FileReadResult{}, osErrorToRPCError(err)
		}
		res.SHA256 = hex.EncodeToString(hasher.Sum(nil))
	}
	// The second check catches a modification that landed during the read.
	if changed, err := s.changed(); err != nil {
		return FileReadResult{}, osErrorToRPCError(err)
	} else if changed {
		h.closeSnapshotLocked(id, s)
		return FileReadResult{}, snapshotChanged(s.path)
	}
	s.lastUsed = snapshotNow()
	if !res.HasMore {
		h.closeSnapshotLocked(id, s)
	}
	return res, nil
}

// readWithSnapshot handles file.read calls that start or continue a snapshot.
func (h *FileHandlers) readWithSnapshot(path string, p FileReadParams) (any, *proto.RPCError) {
	var offset int64
	if p.Offset != nil {
		offset = *p.Offset
	}
	if p.SnapshotID != "" {
		s := h.lookupSnapshot(p.SnapshotID)
		if s == nil {
			return nil, snapshotExpired()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.archive {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "snapshot_id belongs to directory_download"}
		}
		if s.path != path {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "snapshot_id was opened for " + s.path + ", not " + path}
		}
		res, rpcErr := h.readSnapshot(p.SnapshotID, s, offset, p.MaxBytes)
		if rpcErr != nil {
			return nil, rpcErr
		}
		return res, nil
	}
	id, s, rpcErr := h.openSnapshot(path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, rpcErr := h.readSnapshot(id, s, offset, p.MaxBytes)
	if rpcErr != nil {
		h.closeSnapshotLocked(id, s)
		return nil, rpcErr
	}
	return res, nil
}
