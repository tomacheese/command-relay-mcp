package agent

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func runBuiltin(t *testing.T, root, pattern, glob string, maxMatches, maxBytes int64) ContentGrepResult {
	t.Helper()
	return grepBuiltin(context.Background(), root, regexp.MustCompile(pattern), glob, maxMatches, maxBytes)
}

type grepHit struct {
	Path string
	Line int
	Text string
}

func hits(res ContentGrepResult) []grepHit {
	out := []grepHit{}
	for _, m := range res.Matches {
		out = append(out, grepHit{m.Path, m.Line, m.Text})
	}
	return out
}

func TestGrepBuiltin_ReturnsPathLineAndText(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"a.txt":     "alpha\nneedle one\nbeta\r\nneedle two\r\n",
		"sub/b.txt": "no match\nlast needle",
	})
	res := runBuiltin(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{
		{filepath.Join(root, "a.txt"), 2, "needle one"},
		{filepath.Join(root, "a.txt"), 4, "needle two"},
		{filepath.Join(root, "sub", "b.txt"), 2, "last needle"},
	}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
	if res.Backend != "builtin" || res.Truncated || res.FilesScanned != 2 || res.BytesScanned != 55 {
		t.Fatalf("result = %+v, want builtin, not truncated, 2 files, 55 bytes", res)
	}
}

func TestGrepBuiltin_NoMatchIsEmptySlice(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "x\n"})
	res := runBuiltin(t, root, "zzz", "", 10, 1<<20)
	if res.Matches == nil || len(res.Matches) != 0 {
		t.Fatalf("matches = %#v, want empty non-nil slice", res.Matches)
	}
}

func TestGrepBuiltin_LongLineIsCutAtRuneBoundary(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "x" + strings.Repeat("é", 300) + "\n"})
	res := runBuiltin(t, root, "x", "", 10, 1<<20)
	if len(res.Matches) != 1 {
		t.Fatalf("matches = %v, want 1", res.Matches)
	}
	m := res.Matches[0]
	if !m.TextTruncated || len(m.Text) != 511 || m.Text != "x"+strings.Repeat("é", 255) {
		t.Fatalf("text len=%d truncated=%v, want 511 bytes (the rune straddling byte 512 is dropped whole)", len(m.Text), m.TextTruncated)
	}
}

func TestGrepBuiltin_InvalidUTF8IsReplaced(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "ab\xffcd\n"})
	res := runBuiltin(t, root, "ab", "", 10, 1<<20)
	if len(res.Matches) != 1 || res.Matches[0].Text != "ab�cd" {
		t.Fatalf("matches = %+v, want invalid byte replaced", res.Matches)
	}
}

func TestGrepBuiltin_LineOverCapEndsThatFileOnly(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"a.txt": "needle\n" + strings.Repeat("x", searchLineCap+10) + "\nneedle after\n",
		"b.txt": "needle b\n",
	})
	res := runBuiltin(t, root, "needle", "", 100, 1<<30)
	want := []grepHit{
		{filepath.Join(root, "a.txt"), 1, "needle"},
		{filepath.Join(root, "b.txt"), 1, "needle b"},
	}
	if got := hits(res); !reflect.DeepEqual(got, want) || res.Truncated {
		t.Fatalf("hits = %v truncated=%v, want %v and no truncation", got, res.Truncated, want)
	}
}

func TestGrepBuiltin_MaxMatchesTruncatesOnlyWhenMoreExist(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "n\nn\nn\n"})

	res := runBuiltin(t, root, "n", "", 3, 1<<20)
	if len(res.Matches) != 3 || res.Truncated {
		t.Fatalf("at cap: %d matches truncated=%v, want 3 false", len(res.Matches), res.Truncated)
	}
	res = runBuiltin(t, root, "n", "", 2, 1<<20)
	if len(res.Matches) != 2 || !res.Truncated || res.TruncatedBy != "max_matches" {
		t.Fatalf("over cap: %d matches truncated=%v by=%q, want 2 true max_matches", len(res.Matches), res.Truncated, res.TruncatedBy)
	}
}

func TestGrepBuiltin_ByteCapStopsReadingExactlyAndFlagsTruncation(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "match 1\nmatch 2\nmatch 3\n"}) // 24 bytes

	res := runBuiltin(t, root, "match", "", 100, 10)
	if res.BytesScanned != 10 || !res.Truncated || res.TruncatedBy != "max_bytes_scanned" {
		t.Fatalf("result = %+v, want exactly 10 bytes scanned and max_bytes_scanned", res)
	}
	if got := hits(res); !reflect.DeepEqual(got, []grepHit{{filepath.Join(root, "a.txt"), 1, "match 1"}}) {
		t.Fatalf("hits = %v, want only line 1 (line 2 is cut to \"ma\" by the cap and no longer matches)", got)
	}
}

func TestGrepBuiltin_ByteCapMetExactlyIsNotTruncation(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "match\n"}) // 6 bytes

	res := runBuiltin(t, root, "match", "", 100, 6)
	if res.Truncated || res.BytesScanned != 6 || len(res.Matches) != 1 {
		t.Fatalf("result = %+v, want complete scan of 6 bytes", res)
	}
}

func TestGrepBuiltin_ByteCapSpentBeforeNextFileIsTruncation(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "match\n", "b.txt": "match\n"})

	res := runBuiltin(t, root, "match", "", 100, 6)
	if !res.Truncated || res.TruncatedBy != "max_bytes_scanned" || len(res.Matches) != 1 || res.BytesScanned != 6 {
		t.Fatalf("result = %+v, want one match then max_bytes_scanned", res)
	}
}

func TestGrepBuiltin_SkipsBinaryAndCountsSniffedBytes(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"bin.dat": "needle\x00needle\n",
		"ok.txt":  "needle\n",
	})
	res := runBuiltin(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "ok.txt"), 1, "needle"}}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
	if res.BytesScanned != 14+7 {
		t.Fatalf("bytes_scanned = %d, want 21 (binary file bytes read for the sniff count)", res.BytesScanned)
	}
}

func TestGrepBuiltin_SkipsUnreadableFileAndDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced here")
	}
	root := t.TempDir()
	writeTree(t, root, map[string]string{"locked.txt": "needle\n", "ok.txt": "needle\n", "lockdir/x.txt": "needle\n"})
	if err := os.Chmod(filepath.Join(root, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "lockdir"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(filepath.Join(root, "lockdir"), 0o755) })

	res := runBuiltin(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "ok.txt"), 1, "needle"}}
	if got := hits(res); !reflect.DeepEqual(got, want) || res.Truncated {
		t.Fatalf("hits = %v truncated=%v, want %v", got, res.Truncated, want)
	}
}

func TestGrepBuiltin_GlobRestrictsFilesAndHiddenFilesAreSearched(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.go": "needle\n", "a.txt": "needle\n", ".h.go": "needle\n"})
	res := runBuiltin(t, root, "needle", "*.go", 100, 1<<20)
	want := []grepHit{
		{filepath.Join(root, ".h.go"), 1, "needle"},
		{filepath.Join(root, "a.go"), 1, "needle"},
	}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

func TestGrepBuiltin_DoesNotFollowSymlinks(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"secret.txt": "needle\n"})
	writeTree(t, root, map[string]string{"real.txt": "needle\n"})
	mustSymlink(t, outside, filepath.Join(root, "linkdir"))
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt"))

	res := runBuiltin(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "real.txt"), 1, "needle"}}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

func TestGrepBuiltin_EntryLimitAndTimeoutReturnResultsSoFar(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"a.txt": "needle\n", "b.txt": "needle\n", "c.txt": "needle\n"})

	old := searchMaxEntries
	searchMaxEntries = 2
	res := runBuiltin(t, root, "needle", "", 100, 1<<20)
	searchMaxEntries = old
	if len(res.Matches) != 2 || !res.Truncated || res.TruncatedBy != "entries_visited" {
		t.Fatalf("entry cap: %+v, want 2 matches and entries_visited", res)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res = grepBuiltin(ctx, root, regexp.MustCompile("needle"), "", 100, 1<<20)
	if !res.Truncated || res.TruncatedBy != "timeout" {
		t.Fatalf("cancelled: %+v, want timeout", res)
	}

	oldTimeout := searchTimeout
	searchTimeout = time.Nanosecond
	t.Cleanup(func() { searchTimeout = oldTimeout })
	time.Sleep(time.Millisecond)
	res = runBuiltin(t, root, "needle", "", 100, 1<<20)
	if !res.Truncated || res.TruncatedBy != "timeout" {
		t.Fatalf("timeout: %+v, want timeout", res)
	}
}
