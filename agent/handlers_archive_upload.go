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

// ArchiveUploadParams are the file.upload parameters with Destination (the
// directory to extract into) in place of Path.
type ArchiveUploadParams struct {
	Destination         string `json:"destination"`
	UploadID            string `json:"upload_id"`
	Offset              *int64 `json:"offset,omitempty"`
	ContentBase64       string `json:"content_base64"`
	ExpectedChunkSHA256 string `json:"expected_chunk_sha256,omitempty"`
	Commit              bool   `json:"commit,omitempty"`
	ExpectedSHA256      string `json:"expected_sha256,omitempty"`
}

// ArchiveUploadResult is the file.upload result plus, on commit, what was
// extracted.
type ArchiveUploadResult struct {
	FileUploadResult
	Extracted *extractSummary `json:"extracted,omitempty"`
}

// ArchiveUpload implements archive.upload: the chunked upload of file.upload
// followed, on commit, by extraction of the tar.gz into Destination. The
// archive is extracted into a staging directory next to Destination and
// renamed into place, so a failed extraction leaves Destination untouched.
func (h *FileHandlers) ArchiveUpload(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p ArchiveUploadParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, invalidUpload("%s", err.Error())
	}
	var extracted extractSummary
	res, rpcErr := h.uploadCore(ctx, FileUploadParams{
		UploadID: p.UploadID, Offset: p.Offset, ContentBase64: p.ContentBase64,
		ExpectedChunkSHA256: p.ExpectedChunkSHA256, Commit: p.Commit, ExpectedSHA256: p.ExpectedSHA256,
	}, uploadSpec{
		resolve: func() (string, *proto.RPCError) {
			destination, rpcErr := validatePath(p.Destination)
			if rpcErr != nil {
				return "", rpcErr
			}
			return destination, checkArchiveDestination(destination)
		},
		createTemp: func(target, temp string) *proto.RPCError {
			return createEmptyTemp(target, temp, 0o600)
		},
		commit: func(ctx context.Context, target, temp string) *proto.RPCError {
			return h.commitArchive(ctx, p.UploadID, target, temp, &extracted)
		},
	})
	if rpcErr != nil {
		return nil, rpcErr
	}
	out := ArchiveUploadResult{FileUploadResult: res}
	if res.Committed {
		out.Extracted = &extracted
	}
	return out, nil
}

// checkArchiveDestination requires the parent to exist and the destination to
// be absent or an empty directory that is not a symlink.
func checkArchiveDestination(destination string) *proto.RPCError {
	parent := filepath.Dir(destination)
	parentInfo, err := os.Stat(parent)
	if err != nil {
		return osErrorToRPCError(err)
	}
	if !parentInfo.IsDir() {
		return invalidUpload("%s is not a directory", parent)
	}
	info, err := os.Lstat(destination)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return osErrorToRPCError(err)
	}
	if !info.IsDir() {
		return invalidUpload("archive destination %s must be absent or an empty directory", destination)
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return osErrorToRPCError(err)
	}
	if len(entries) > 0 {
		return invalidUpload("archive destination %s is not empty", destination)
	}
	return nil
}

// extractStagingPath is the directory the archive is extracted into before it
// is renamed to the destination.
func extractStagingPath(destination, uploadID string) string {
	dir, base := filepath.Split(destination)
	if runes := []rune(base); len(runes) > maxTempNameBaseRunes {
		base = string(runes[:maxTempNameBaseRunes])
	}
	return filepath.Join(dir, "."+base+".extract-"+uploadID)
}

// commitArchive extracts temp into destination. A cancelled extraction keeps
// temp so the commit can be retried; any other failure after extraction
// started deletes it, because the archive was consumed.
func (h *FileHandlers) commitArchive(ctx context.Context, uploadID, destination, temp string, summary *extractSummary) *proto.RPCError {
	unlock := h.lockUpload(destination)
	defer unlock()
	if rpcErr := checkArchiveDestination(destination); rpcErr != nil {
		return rpcErr
	}

	staging := extractStagingPath(destination, uploadID)
	if err := os.Mkdir(staging, 0o700); err != nil {
		if os.IsExist(err) {
			return invalidUpload("extraction directory %s already exists; use a new upload_id", staging)
		}
		return osErrorToRPCError(err)
	}
	discard := func() {
		if err := os.RemoveAll(staging); err != nil {
			log.Printf("agent: cannot remove extraction directory %q: %v", staging, err)
		}
	}
	consume := func() {
		discard()
		if err := os.Remove(temp); err != nil && !os.IsNotExist(err) {
			log.Printf("agent: cannot remove uploaded archive %q: %v", temp, err)
		}
		h.unregisterUploadTemp(temp)
	}

	archive, err := os.Open(temp)
	if err != nil {
		discard()
		return osErrorToRPCError(err)
	}
	extracted, err := extractArchive(ctx, archive, staging)
	// The archive must be closed before it can be deleted on Windows.
	archive.Close()
	if err != nil {
		var archiveErr *archiveRPCError
		if errors.As(err, &archiveErr) {
			if archiveErr.rpc.Code == proto.ErrTimeout {
				discard()
			} else {
				consume()
			}
			return archiveErr.rpc
		}
		consume()
		return osErrorToRPCError(err)
	}

	if rpcErr := checkArchiveDestination(destination); rpcErr != nil {
		consume()
		return rpcErr
	}
	if err := os.Chmod(staging, 0o755); err != nil {
		consume()
		return osErrorToRPCError(err)
	}
	// Windows cannot rename onto an existing directory, even an empty one.
	if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
		consume()
		return osErrorToRPCError(err)
	}
	if err := renameFile(staging, destination); err != nil {
		consume()
		return osErrorToRPCError(err)
	}
	if err := os.Remove(temp); err != nil && !os.IsNotExist(err) {
		log.Printf("agent: cannot remove uploaded archive %q: %v", temp, err)
	}
	h.unregisterUploadTemp(temp)
	*summary = extracted
	return nil
}
