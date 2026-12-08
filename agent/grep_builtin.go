package agent

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"regexp"
)

const backendBuiltin = "builtin"

type ContentGrepMatch struct {
	Path          string `json:"path"`
	Line          int    `json:"line"`
	Text          string `json:"text"`
	TextTruncated bool   `json:"text_truncated"`
}

type ContentGrepResult struct {
	Backend      string             `json:"backend"`
	Matches      []ContentGrepMatch `json:"matches"`
	Truncated    bool               `json:"truncated"`
	TruncatedBy  string             `json:"truncated_by"`
	FilesScanned int                `json:"files_scanned"`
	BytesScanned int64              `json:"bytes_scanned"`
}

func newGrepResult(backend string) ContentGrepResult {
	return ContentGrepResult{Backend: backend, Matches: []ContentGrepMatch{}}
}

func (r *ContentGrepResult) truncate(reason string) {
	r.Truncated, r.TruncatedBy = true, reason
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// grepBuiltin searches with the Go regexp engine over a plain walk: it does
// not read ignore files and it searches hidden files.
func grepBuiltin(ctx context.Context, root string, re *regexp.Regexp, glob string, maxMatches int64, maxBytes int64) ContentGrepResult {
	result := newGrepResult(backendBuiltin)
	reason := walkFiles(ctx, root, glob, func(ctx context.Context, file string, _ fs.DirEntry) bool {
		remaining := maxBytes - result.BytesScanned
		if remaining <= 0 {
			result.truncate(truncatedByMaxBytes)
			return true
		}
		return grepBuiltinFile(ctx, file, re, remaining, maxMatches, &result)
	})
	if !result.Truncated && reason != "" {
		result.truncate(reason)
	}
	return result
}

// grepBuiltinFile scans one file and reports whether the walk must stop.
// Reading never passes remaining bytes, so BytesScanned never exceeds the cap.
func grepBuiltinFile(ctx context.Context, file string, re *regexp.Regexp, remaining, maxMatches int64, result *ContentGrepResult) bool {
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	// Skip a path that is no longer a regular file (for example a directory
	// or device put there after the walk); os.Open has already followed any
	// symlink, so this checks the target.
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return false
	}

	counter := &countingReader{r: io.LimitReader(f, remaining)}
	br := bufio.NewReaderSize(counter, searchBinarySniff)
	defer func() { result.BytesScanned += counter.n }()
	result.FilesScanned++

	head, _ := br.Peek(searchBinarySniff)
	if bytes.IndexByte(head, 0) >= 0 {
		return false
	}

	var line []byte
	for lineNo := 1; ; lineNo++ {
		if ctx.Err() != nil {
			result.truncate(truncatedByTimeout)
			return true
		}
		var readErr error
		line, readErr = readCappedLine(br, line[:0])
		if line == nil {
			// A line over the cap ends this file; a read error or EOF with
			// nothing buffered ends it too.
			return capProvenReached(f, counter, remaining, result)
		}
		if re.Match(trimLineEnd(line)) {
			if int64(len(result.Matches)) == maxMatches {
				result.truncate(truncatedByMaxMatches)
				return true
			}
			text, cut := clampText(trimLineEnd(line))
			result.Matches = append(result.Matches, ContentGrepMatch{Path: file, Line: lineNo, Text: text, TextTruncated: cut})
		}
		if readErr != nil {
			return capProvenReached(f, counter, remaining, result)
		}
	}
}

// readCappedLine appends one line (with its terminator) to buf. It returns a
// nil slice when there is nothing more to read in this file: EOF with no
// data, a read error with no data, or a line over searchLineCap (the error,
// if any, is still returned). Otherwise a non-nil error (EOF or a read error)
// comes with the final line, which has no terminator.
func readCappedLine(br *bufio.Reader, buf []byte) ([]byte, error) {
	if buf == nil {
		buf = []byte{}
	}
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > searchLineCap {
			return nil, err
		}
		buf = append(buf, frag...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && len(buf) == 0 {
			return nil, err
		}
		return buf, err
	}
}

func trimLineEnd(line []byte) []byte {
	line = bytes.TrimSuffix(line, []byte("\n"))
	return bytes.TrimSuffix(line, []byte("\r"))
}

// capProvenReached reports whether the file ended because the byte cap cut
// it off while unread bytes remain, and marks the result truncated if so.
// The caller stops the walk exactly when this returns true.
func capProvenReached(f *os.File, counter *countingReader, remaining int64, result *ContentGrepResult) bool {
	if counter.n < remaining {
		return false
	}
	var one [1]byte
	if n, _ := f.Read(one[:]); n > 0 {
		result.truncate(truncatedByMaxBytes)
		return true
	}
	return false
}
