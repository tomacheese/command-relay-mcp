package agent

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"command-relay-mcp/internal/proto"
)

// Extraction limits bound a decompression bomb. They are variables only so
// tests can lower them.
var (
	maxExtractEntries     = 200000
	maxExtractFileBytes   = int64(16) << 30
	maxExtractStreamBytes = int64(20) << 30
)

const extractCopyBlockBytes = 1 << 20

type extractSummary struct {
	Files       int   `json:"files"`
	Directories int   `json:"directories"`
	Bytes       int64 `json:"bytes"`
}

// archiveRPCError is an extraction failure that already has its protocol
// code; any other error from extractArchive is a filesystem failure.
type archiveRPCError struct{ rpc *proto.RPCError }

func (e *archiveRPCError) Error() string { return e.rpc.Error() }

func archiveError(code, format string, args ...any) error {
	return &archiveRPCError{rpc: &proto.RPCError{Code: code, Message: fmt.Sprintf(format, args...)}}
}

// streamLimit fails once more than left bytes were read, so padding-only and
// highly compressible archives are bounded as well as their file bytes.
type streamLimit struct {
	r    io.Reader
	left int64
}

func (l *streamLimit) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		return n, archiveError(proto.ErrInvalidRequest, "archive expands to more than %d bytes", maxExtractStreamBytes)
	}
	return n, err
}

// extractArchive unpacks a gzip-compressed tar into staging, which must be an
// existing directory. Only regular files and directories are created, so no
// entry can redirect a later write. The first rejected entry aborts and the
// caller removes staging.
func extractArchive(ctx context.Context, archive io.Reader, staging string) (extractSummary, error) {
	var summary extractSummary
	zr, err := gzip.NewReader(archive)
	if err != nil {
		return summary, archiveError(proto.ErrInvalidRequest, "archive is not gzip-compressed: %v", err)
	}
	stream := &streamLimit{r: zr, left: maxExtractStreamBytes}
	tr := tar.NewReader(stream)
	windows := runtime.GOOS == "windows"
	entries := 0
	for {
		if err := ctx.Err(); err != nil {
			return summary, archiveError(proto.ErrTimeout, "archive extraction was canceled")
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return summary, readError(err)
		}
		if entries++; entries > maxExtractEntries {
			return summary, archiveError(proto.ErrInvalidRequest, "archive has more than %d entries", maxExtractEntries)
		}
		isDir := hdr.Typeflag == tar.TypeDir
		if !isDir && hdr.Typeflag != tar.TypeReg {
			return summary, archiveError(proto.ErrInvalidRequest, "entry %q has unsupported type %q; only regular files and directories are extracted", hdr.Name, string(hdr.Typeflag))
		}
		// tar.Reader reports a PAX sparse file as a regular entry whose holes
		// expand without reading the stream, which would bypass the stream cap.
		for key := range hdr.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return summary, archiveError(proto.ErrInvalidRequest, "entry %q is a sparse file; sparse entries are not extracted", hdr.Name)
			}
		}
		name, err := validateArchiveName(hdr.Name, isDir, windows)
		if err != nil {
			return summary, archiveError(proto.ErrInvalidRequest, "%v", err)
		}
		dest := filepath.Join(staging, filepath.FromSlash(name))
		if rel, err := filepath.Rel(staging, dest); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return summary, archiveError(proto.ErrInvalidRequest, "entry %q resolves outside the destination", hdr.Name)
		}
		if isDir {
			if err := os.MkdirAll(dest, 0o755); err != nil {
				return summary, entryError(hdr.Name, err)
			}
			summary.Directories++
			continue
		}
		if err := extractFile(ctx, tr, hdr, dest, &summary); err != nil {
			return summary, err
		}
	}
	if _, err := io.Copy(io.Discard, stream); err != nil {
		return summary, readError(err)
	}
	return summary, nil
}

func extractFile(ctx context.Context, tr *tar.Reader, hdr *tar.Header, dest string, summary *extractSummary) error {
	if hdr.Size < 0 || hdr.Size > maxExtractFileBytes-summary.Bytes {
		return archiveError(proto.ErrInvalidRequest, "entry %q would exceed the %d byte extraction limit", hdr.Name, maxExtractFileBytes)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return entryError(hdr.Name, err)
	}
	mode := os.FileMode(0o644)
	if hdr.Mode&0o111 != 0 {
		mode = 0o755
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if _, statErr := os.Lstat(dest); statErr == nil {
			return archiveError(proto.ErrInvalidRequest, "entry %q collides with another entry: %v", hdr.Name, err)
		}
		return entryError(hdr.Name, err)
	}
	for remaining := hdr.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			f.Close()
			return archiveError(proto.ErrTimeout, "archive extraction was canceled")
		}
		n, err := io.CopyN(f, tr, min(remaining, extractCopyBlockBytes))
		remaining -= n
		if err != nil {
			f.Close()
			return readError(err)
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	// The create mode is filtered by the umask; the executable flag must not
	// depend on it.
	if err := os.Chmod(dest, mode); err != nil {
		return err
	}
	summary.Files++
	summary.Bytes += hdr.Size
	return nil
}

// readError keeps limit and cancellation errors as they are and reports
// anything else from the gzip or tar layer as a corrupt archive.
func readError(err error) error {
	var archiveErr *archiveRPCError
	if errors.As(err, &archiveErr) {
		return err
	}
	return archiveError(proto.ErrInvalidRequest, "archive is corrupt: %v", err)
}

// entryError reports a collision between entries as an archive fault and
// leaves a real filesystem failure (permissions, a full disk) as it is.
func entryError(name string, err error) error {
	if errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTDIR) {
		return archiveError(proto.ErrInvalidRequest, "entry %q collides with another entry: %v", name, err)
	}
	return err
}
