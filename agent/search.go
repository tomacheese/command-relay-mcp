package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

// searchMaxEntries and searchTimeout are variables only so tests can lower
// them; the MCP interface does not expose them.
var (
	searchMaxEntries = 200000
	searchTimeout    = 20 * time.Second
)

const (
	searchLineCap        = 1 << 20
	searchTextCap        = 512
	searchBinarySniff    = 8192
	searchDefaultResults = 100
	searchMaxResults     = 1000
	searchMaxGlob        = 255
)

const (
	truncatedByMaxResults     = "max_results"
	truncatedByMaxMatches     = "max_matches"
	truncatedByMaxBytes       = "max_bytes_scanned"
	truncatedByEntriesVisited = "entries_visited"
	truncatedByTimeout        = "timeout"
)

type FileSearchParams struct {
	Root        string `json:"root"`
	NamePattern string `json:"name_pattern"`
	MaxResults  *int64 `json:"max_results,omitempty"`
}

type FileSearchMatch struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
}

type FileSearchResult struct {
	Matches     []FileSearchMatch `json:"matches"`
	Truncated   bool              `json:"truncated"`
	TruncatedBy string            `json:"truncated_by"`
}

// Search implements file.search. It matches regular files by base name and
// never follows symlinks below root.
func (h *FileHandlers) Search(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p FileSearchParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	if rpcErr := validateGlob(p.NamePattern, "name_pattern", false); rpcErr != nil {
		return nil, rpcErr
	}
	limit, rpcErr := optionalLimit(p.MaxResults, "max_results", searchDefaultResults, 1, searchMaxResults)
	if rpcErr != nil {
		return nil, rpcErr
	}
	root, rpcErr := resolveSearchRoot(p.Root)
	if rpcErr != nil {
		return nil, rpcErr
	}

	result := FileSearchResult{Matches: []FileSearchMatch{}}
	reason := walkFiles(ctx, root, p.NamePattern, func(_ context.Context, file string, d fs.DirEntry) bool {
		info, err := d.Info()
		if err != nil {
			return false
		}
		if int64(len(result.Matches)) == limit {
			result.Truncated, result.TruncatedBy = true, truncatedByMaxResults
			return true
		}
		result.Matches = append(result.Matches, FileSearchMatch{
			Path: file, Size: info.Size(), ModTime: info.ModTime().UTC().Format(time.RFC3339),
		})
		return false
	})
	if !result.Truncated && reason != "" {
		result.Truncated, result.TruncatedBy = true, reason
	}
	return result, nil
}

// resolveSearchRoot cleans root, resolves a symlinked root once because
// filepath.WalkDir does not descend into one, and requires a directory.
func resolveSearchRoot(root string) (string, *proto.RPCError) {
	abs, rpcErr := validatePath(root)
	if rpcErr != nil {
		return "", rpcErr
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", osErrorToRPCError(err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", osErrorToRPCError(err)
	}
	if !info.IsDir() {
		return "", &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("root %q is not a directory", root)}
	}
	return resolved, nil
}

// validateGlob checks a base-name glob. strict additionally rejects the
// characters that path.Match and ripgrep's glob syntax interpret differently,
// so every content_grep backend accepts the same grammar.
func validateGlob(glob, field string, strict bool) *proto.RPCError {
	if len(glob) < 1 || len(glob) > searchMaxGlob {
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("%s must be 1 to %d bytes, got %d", field, searchMaxGlob, len(glob))}
	}
	if _, err := path.Match(glob, ""); err != nil {
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("%s %q is not a valid glob: %v", field, glob, err)}
	}
	if strict && strings.ContainsAny(glob, `/\{}!`) {
		return &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("%s %q must not contain any of / \\ { } !", field, glob)}
	}
	return nil
}

// optionalLimit returns def when v is omitted. An explicit value outside
// [min, max] is rejected, so 0 is never read as "omitted".
func optionalLimit(v *int64, field string, def, min, max int64) (int64, *proto.RPCError) {
	if v == nil {
		return def, nil
	}
	if *v < min || *v > max {
		return 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("%s must be between %d and %d, got %d", field, min, max, *v)}
	}
	return *v, nil
}

// clampText makes line valid UTF-8 and cuts it to searchTextCap bytes at a
// rune boundary.
func clampText(line []byte) (string, bool) {
	text := strings.ToValidUTF8(string(line), "�")
	if len(text) <= searchTextCap {
		return text, false
	}
	cut := searchTextCap
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut], true
}

// walkFiles calls visit for every regular file under root whose base name
// matches glob (all files when glob is empty). Unreadable directories and
// vanished entries are skipped, symlinks are never followed. visit returns
// true to stop. The result is "" when the walk ended or was stopped by visit,
// else the truncation reason ("entries_visited" or "timeout").
func walkFiles(ctx context.Context, root, glob string, visit func(ctx context.Context, path string, d fs.DirEntry) bool) string {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	entries := 0
	reason := ""
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			reason = truncatedByTimeout
			return fs.SkipAll
		}
		if err != nil || d == nil || p == root {
			return nil
		}
		entries++
		if entries > searchMaxEntries {
			reason = truncatedByEntriesVisited
			return fs.SkipAll
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if glob != "" {
			if ok, _ := path.Match(glob, d.Name()); !ok {
				return nil
			}
		}
		if visit(ctx, p, d) {
			return fs.SkipAll
		}
		return nil
	})
	return reason
}
