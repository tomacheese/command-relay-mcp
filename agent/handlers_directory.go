package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"

	"command-relay-mcp/internal/proto"
)

const maxDirectoryExcludes = 64

// DirectoryDownloadParams is a start call (no DownloadID) or a chunk call
// (DownloadID set). Exclude and MaxArchiveBytes belong to the start call;
// Offset, MaxBytes and Encoding belong to chunk calls.
type DirectoryDownloadParams struct {
	Path            string   `json:"path"`
	DownloadID      string   `json:"download_id,omitempty"`
	Offset          *int64   `json:"offset,omitempty"`
	MaxBytes        *int64   `json:"max_bytes,omitempty"`
	Encoding        string   `json:"encoding,omitempty"`
	Exclude         []string `json:"exclude,omitempty"`
	MaxArchiveBytes *int64   `json:"max_archive_bytes,omitempty"`
}

// DirectoryDownloadResult describes the archive, not the directory: Size,
// MTime and SHA256 are those of the temporary tar.gz that the chunk calls read.
type DirectoryDownloadResult struct {
	FileDownloadResult
	Entries         int `json:"entries"`
	SkippedSymlinks int `json:"skipped_symlinks"`
	SkippedOther    int `json:"skipped_other"`
}

// DirectoryDownload implements directory.download. The start call packs the
// directory into a temporary archive and pins it as a snapshot; chunk calls
// are file.download chunk calls against that snapshot.
func (h *FileHandlers) DirectoryDownload(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p DirectoryDownloadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidUpload("%s", err.Error())
	}
	path, rpcErr := validatePath(p.Path)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if p.DownloadID != "" {
		switch {
		case p.Exclude != nil:
			return nil, invalidUpload("exclude is only valid without download_id")
		case p.MaxArchiveBytes != nil:
			return nil, invalidUpload("max_archive_bytes is only valid without download_id")
		}
		return h.downloadChunk(path, FileDownloadParams{Path: path, DownloadID: p.DownloadID, Offset: p.Offset, MaxBytes: p.MaxBytes, Encoding: p.Encoding}, true)
	}
	return h.startDirectoryDownload(ctx, path, p)
}

func (h *FileHandlers) startDirectoryDownload(ctx context.Context, path string, p DirectoryDownloadParams) (any, *proto.RPCError) {
	switch {
	case p.Offset != nil:
		return nil, invalidUpload("offset is only valid with download_id")
	case p.MaxBytes != nil:
		return nil, invalidUpload("max_bytes is only valid with download_id")
	case p.Encoding != "":
		return nil, invalidUpload("encoding is only valid with download_id")
	case p.MaxArchiveBytes == nil:
		return nil, invalidUpload("max_archive_bytes is required")
	case *p.MaxArchiveBytes < 1:
		return nil, invalidUpload("max_archive_bytes must be at least 1, got %d", *p.MaxArchiveBytes)
	case len(p.Exclude) > maxDirectoryExcludes:
		return nil, invalidUpload("exclude must have at most %d patterns, got %d", maxDirectoryExcludes, len(p.Exclude))
	}
	for _, glob := range p.Exclude {
		if rpcErr := validateGlob(glob, "exclude", true); rpcErr != nil {
			return nil, rpcErr
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	if !info.IsDir() {
		return nil, invalidUpload("%s is not a directory", path)
	}
	// WalkDir does not follow a symlinked root, so resolve it or the archive
	// would be empty.
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	if !h.snapshotSlotAvailable() {
		return nil, tooManySnapshots()
	}

	tmp, err := os.CreateTemp(archiveTempDir(), "command-relay-dir-*.tar.gz")
	if err != nil {
		return nil, osErrorToRPCError(err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		if err := os.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
			log.Printf("agent: cannot remove temporary directory archive %q: %v", tmpPath, err)
		}
	}

	tmpInfo, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		cleanup()
		return nil, osErrorToRPCError(err)
	}
	packed, err := packDirectory(ctx, root, packOptions{Exclude: p.Exclude, MaxArchiveBytes: *p.MaxArchiveBytes, Output: tmpInfo}, tmp)
	if err == nil {
		err = tmp.Close()
	} else {
		tmp.Close()
	}
	if err != nil {
		cleanup()
		return nil, packErrorToRPCError(ctx, err)
	}

	file, err := openForRead(tmpPath)
	if err != nil {
		cleanup()
		return nil, osErrorToRPCError(err)
	}
	archiveInfo, err := file.Stat()
	if err != nil {
		file.Close()
		cleanup()
		return nil, osErrorToRPCError(err)
	}
	digest, hashed, err := hashPinned(ctx, &snapshot{file: file, size: archiveInfo.Size()})
	if err != nil {
		file.Close()
		cleanup()
		if ctx.Err() != nil {
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "directory download was canceled"}
		}
		return nil, osErrorToRPCError(err)
	}
	if hashed != archiveInfo.Size() {
		file.Close()
		cleanup()
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: "temporary archive changed while it was hashed"}
	}
	id, s, rpcErr := h.registerSnapshot(file, path, archiveInfo, digest, true, cleanup)
	if rpcErr != nil {
		cleanup()
		return nil, rpcErr
	}
	return DirectoryDownloadResult{
		FileDownloadResult: newFileDownloadResult(id, s),
		Entries:            packed.Entries,
		SkippedSymlinks:    packed.SkippedSymlinks,
		SkippedOther:       packed.SkippedOther,
	}, nil
}

func packErrorToRPCError(ctx context.Context, err error) *proto.RPCError {
	switch {
	case ctx.Err() != nil:
		return &proto.RPCError{Code: proto.ErrTimeout, Message: "directory download was canceled"}
	case errors.Is(err, errArchiveTooLarge):
		return &proto.RPCError{Code: proto.ErrArchiveTooLarge, Message: err.Error()}
	case errors.Is(err, errSourceChanged):
		return &proto.RPCError{Code: proto.ErrSnapshotChanged, Message: err.Error()}
	case errors.Is(err, errUnarchivableName):
		return invalidUpload("%s", err.Error())
	default:
		return osErrorToRPCError(err)
	}
}
