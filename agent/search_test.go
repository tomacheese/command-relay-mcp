package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// tempRoot returns a temp directory with symlinks resolved, because the search
// tools report resolved paths (Windows expands 8.3 short names such as
// RUNNER~1).
func tempRoot(t *testing.T) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func runSearch(t *testing.T, p FileSearchParams) (FileSearchResult, *proto.RPCError) {
	t.Helper()
	res, rpcErr := (&FileHandlers{}).Search(context.Background(), mustMarshal(t, p))
	if rpcErr != nil {
		return FileSearchResult{}, rpcErr
	}
	return res.(FileSearchResult), nil
}

func searchPaths(res FileSearchResult) []string {
	out := []string{}
	for _, m := range res.Matches {
		out = append(out, m.Path)
	}
	return out
}

func TestFileSearch_MatchesRegularFilesByBaseName(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{
		"a.conf":         "1",
		"sub/b.conf":     "22",
		"sub/c.txt":      "3",
		".hidden.conf":   "4",
		"dir.conf/x.txt": "5",
	})
	res, rpcErr := runSearch(t, FileSearchParams{Root: root, NamePattern: "*.conf"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	want := []string{
		filepath.Join(root, ".hidden.conf"),
		filepath.Join(root, "a.conf"),
		filepath.Join(root, "sub", "b.conf"),
	}
	if got := searchPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v (directory dir.conf must not match)", got, want)
	}
	if res.Truncated || res.TruncatedBy != "" {
		t.Fatalf("truncated = %v/%q, want false/empty", res.Truncated, res.TruncatedBy)
	}
	if res.Matches[2].Size != 2 {
		t.Fatalf("size = %d, want 2", res.Matches[2].Size)
	}
}

func TestFileSearch_NoMatchesIsEmptySliceNotNull(t *testing.T) {
	res, rpcErr := runSearch(t, FileSearchParams{Root: t.TempDir(), NamePattern: "*.none"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	if res.Matches == nil || len(res.Matches) != 0 {
		t.Fatalf("matches = %#v, want empty non-nil slice", res.Matches)
	}
}

func TestFileSearch_MaxResultsTruncatesOnlyWhenMoreExist(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "", "b.txt": "", "c.txt": ""})

	res, _ := runSearch(t, FileSearchParams{Root: root, NamePattern: "*.txt", MaxResults: int64Ptr(3)})
	if len(res.Matches) != 3 || res.Truncated {
		t.Fatalf("exactly at cap: %d matches truncated=%v, want 3 false", len(res.Matches), res.Truncated)
	}

	res, _ = runSearch(t, FileSearchParams{Root: root, NamePattern: "*.txt", MaxResults: int64Ptr(2)})
	if len(res.Matches) != 2 || !res.Truncated || res.TruncatedBy != "max_results" {
		t.Fatalf("over cap: %d matches truncated=%v by=%q, want 2 true max_results", len(res.Matches), res.Truncated, res.TruncatedBy)
	}
}

func TestFileSearch_InvalidInputIsInvalidRequest(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"f.txt": ""})
	tooLong := strings.Repeat("a", 256)
	cases := []struct {
		name    string
		params  FileSearchParams
		message string
	}{
		{"empty root", FileSearchParams{NamePattern: "*"}, "path must not be empty"},
		{"nul root", FileSearchParams{Root: "a\x00b", NamePattern: "*"}, "path must not contain a NUL byte"},
		{"file as root", FileSearchParams{Root: filepath.Join(root, "f.txt"), NamePattern: "*"}, fmt.Sprintf("root %q is not a directory", filepath.Join(root, "f.txt"))},
		{"empty pattern", FileSearchParams{Root: root}, "name_pattern must be 1 to 255 bytes, got 0"},
		{"long pattern", FileSearchParams{Root: root, NamePattern: tooLong}, "name_pattern must be 1 to 255 bytes, got 256"},
		{"bad glob", FileSearchParams{Root: root, NamePattern: "[a"}, `name_pattern "[a" is not a valid glob: syntax error in pattern`},
		{"zero max", FileSearchParams{Root: root, NamePattern: "*", MaxResults: int64Ptr(0)}, "max_results must be between 1 and 1000, got 0"},
		{"huge max", FileSearchParams{Root: root, NamePattern: "*", MaxResults: int64Ptr(1001)}, "max_results must be between 1 and 1000, got 1001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := runSearch(t, tc.params)
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.message {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.message)
			}
		})
	}
}

func TestFileSearch_MissingRootIsInvalidRequest(t *testing.T) {
	_, rpcErr := runSearch(t, FileSearchParams{Root: filepath.Join(t.TempDir(), "nope"), NamePattern: "*"})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
		t.Fatalf("error = %+v, want invalid_request", rpcErr)
	}
}

func TestFileSearch_DoesNotFollowSymlinksBelowRoot(t *testing.T) {
	root := tempRoot(t)
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"secret.txt": "x"})
	writeTree(t, root, map[string]string{"real.txt": "x"})
	mustSymlink(t, outside, filepath.Join(root, "linkdir"))
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt"))

	res, rpcErr := runSearch(t, FileSearchParams{Root: root, NamePattern: "*.txt"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	want := []string{filepath.Join(root, "real.txt")}
	if got := searchPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestFileSearch_SymlinkedRootIsSearched(t *testing.T) {
	real := t.TempDir()
	writeTree(t, real, map[string]string{"a.txt": "x"})
	link := filepath.Join(t.TempDir(), "link")
	mustSymlink(t, real, link)

	res, rpcErr := runSearch(t, FileSearchParams{Root: link, NamePattern: "*.txt"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	resolved, _ := filepath.EvalSymlinks(real)
	want := []string{filepath.Join(resolved, "a.txt")}
	if got := searchPaths(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
}

func TestFileSearch_EntryLimitTruncatesWithResultsSoFar(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "", "b.txt": "", "c.txt": "", "d.txt": ""})
	old := searchMaxEntries
	searchMaxEntries = 2
	t.Cleanup(func() { searchMaxEntries = old })

	res, rpcErr := runSearch(t, FileSearchParams{Root: root, NamePattern: "*.txt"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	want := []string{filepath.Join(root, "a.txt"), filepath.Join(root, "b.txt")}
	if got := searchPaths(res); !reflect.DeepEqual(got, want) || !res.Truncated || res.TruncatedBy != "entries_visited" {
		t.Fatalf("got %v truncated=%v by=%q, want %v true entries_visited", got, res.Truncated, res.TruncatedBy, want)
	}
}

func TestFileSearch_CancelledContextTruncatesAsTimeout(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": ""})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, rpcErr := (&FileHandlers{}).Search(ctx, mustMarshal(t, FileSearchParams{Root: root, NamePattern: "*.txt"}))
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	got := res.(FileSearchResult)
	if !got.Truncated || got.TruncatedBy != "timeout" || len(got.Matches) != 0 {
		t.Fatalf("got %+v, want truncated by timeout with no matches", got)
	}
}

func TestFileSearch_TimeoutLimitTruncates(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": ""})
	old := searchTimeout
	searchTimeout = -time.Second
	t.Cleanup(func() { searchTimeout = old })

	res, rpcErr := runSearch(t, FileSearchParams{Root: root, NamePattern: "*.txt"})
	if rpcErr != nil {
		t.Fatalf("Search: %+v", rpcErr)
	}
	if !res.Truncated || res.TruncatedBy != "timeout" {
		t.Fatalf("got %+v, want truncated by timeout", res)
	}
}

func TestClampText(t *testing.T) {
	long := strings.Repeat("é", 300) // 600 bytes, each rune 2 bytes
	text, truncated := clampText([]byte(long))
	if !truncated || len(text) != 512 || text != strings.Repeat("é", 256) {
		t.Fatalf("len=%d truncated=%v, want 512 true cut on a rune boundary", len(text), truncated)
	}
	text, truncated = clampText([]byte("a\xffb"))
	if truncated || text != "a�b" {
		t.Fatalf("text=%q truncated=%v, want invalid byte replaced", text, truncated)
	}
	cut := strings.Repeat("a", 511) + "é"
	text, truncated = clampText([]byte(cut))
	if !truncated || text != strings.Repeat("a", 511) {
		t.Fatalf("a rune straddling the cap must be dropped whole, got len %d truncated=%v", len(text), truncated)
	}
}
