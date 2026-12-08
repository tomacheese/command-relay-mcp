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
	"path"
	"path/filepath"
	"runtime"
)

var (
	errArchiveTooLarge   = errors.New("archive too large")
	errSourceChanged     = errors.New("source file changed while packing")
	errUnarchivableName  = errors.New("cannot archive")
	archiveCopyBlockSize = int64(1 << 20)
)

// archiveTempDir is where directory.download keeps its temporary archive;
// tests replace it.
var archiveTempDir = os.TempDir

// packBeforeOpen is a test seam that runs after the walk listed a file and
// before packFile opens it.
var packBeforeOpen = func(path string) {}

// packAfterHeader is a test seam that runs after a file's header was written
// and before its content is copied.
var packAfterHeader = func(path string) {}

type packOptions struct {
	// Exclude holds base-name globs that were validated by the caller.
	Exclude         []string
	MaxArchiveBytes int64
	// Output is the file the archive is written to; it is never packed into
	// itself when the walked tree contains it.
	Output os.FileInfo
}

type packResult struct {
	Entries         int
	SkippedSymlinks int
	SkippedOther    int
}

// countingWriter fails the write that takes the compressed size over max, so
// an archive that is too large is never completed.
type countingWriter struct {
	w   io.Writer
	n   int64
	max int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err == nil && c.n > c.max {
		err = fmt.Errorf("%w: the compressed archive exceeds max_archive_bytes %d", errArchiveTooLarge, c.max)
	}
	return n, err
}

// packDirectory writes the contents of root (not root itself) to out as a
// gzip-compressed tar. Symlinks and other special files are skipped and
// counted, never followed. Any error means out holds no usable archive.
func packDirectory(ctx context.Context, root string, opts packOptions, out io.Writer) (packResult, error) {
	var res packResult
	cw := &countingWriter{w: out, max: opts.MaxArchiveBytes}
	zw := gzip.NewWriter(cw)
	tw := tar.NewWriter(zw)
	windows := runtime.GOOS == "windows"

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		for _, glob := range opts.Exclude {
			if ok, _ := path.Match(glob, d.Name()); ok {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		switch {
		case d.IsDir():
			name, err := validateArchiveName(filepath.ToSlash(rel), true, windows)
			if err != nil {
				return fmt.Errorf("%w %s: %v", errUnarchivableName, p, err)
			}
			res.Entries++
			return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o755})
		case d.Type()&fs.ModeSymlink != 0:
			res.SkippedSymlinks++
		case !d.Type().IsRegular():
			res.SkippedOther++
		default:
			name, err := validateArchiveName(filepath.ToSlash(rel), false, windows)
			if err != nil {
				return fmt.Errorf("%w %s: %v", errUnarchivableName, p, err)
			}
			if opts.Output != nil {
				if seen, err := d.Info(); err == nil && os.SameFile(seen, opts.Output) {
					res.SkippedOther++
					return nil
				}
			}
			packed, err := packFile(ctx, tw, p, name, d, windows)
			if err != nil {
				return err
			}
			if packed {
				res.Entries++
			} else {
				res.SkippedOther++
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	if err := tw.Close(); err != nil {
		return res, err
	}
	if err := zw.Close(); err != nil {
		return res, err
	}
	return res, nil
}

// packFile copies one regular file. It reports false when the path no longer
// holds the regular file the walk saw (swapped for a link or special file), so
// a link planted during packing is never followed.
func packFile(ctx context.Context, tw *tar.Writer, p, name string, d fs.DirEntry, windows bool) (bool, error) {
	seen, err := d.Info()
	if err != nil {
		return false, sourceChanged(p, err)
	}
	packBeforeOpen(p)
	f, err := openForRead(p)
	if err != nil {
		return false, sourceChanged(p, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(seen, info) {
		return false, nil
	}
	mode := int64(0o644)
	if !windows && info.Mode()&0o111 != 0 {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
		return false, err
	}
	packAfterHeader(p)
	for remaining := info.Size(); remaining > 0; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := io.CopyN(tw, f, min(remaining, archiveCopyBlockSize))
		remaining -= n
		if err == io.EOF {
			return false, fmt.Errorf("%w: %s", errSourceChanged, p)
		}
		if err != nil {
			return false, err
		}
	}
	// CopyN stops at the size seen at open time, so growth needs a read past it.
	var probe [1]byte
	if n, _ := f.Read(probe[:]); n > 0 {
		return false, fmt.Errorf("%w: %s", errSourceChanged, p)
	}
	return true, nil
}

// sourceChanged maps a file that vanished after the walk listed it to a
// change; any other error keeps its OS identity.
func sourceChanged(p string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", errSourceChanged, p)
	}
	return err
}
