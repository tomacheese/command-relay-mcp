package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func requireRipgrep(t *testing.T) string {
	t.Helper()
	rg, err := lookupRipgrep()
	if err != nil {
		t.Skipf("ripgrep not installed: %v", err)
	}
	return rg
}

func runRipgrep(t *testing.T, root, pattern, glob string, maxMatches, maxBytes int64) ContentGrepResult {
	t.Helper()
	rg := requireRipgrep(t)
	res, rpcErr, startErr := grepRipgrep(context.Background(), rg, root, pattern, glob, maxMatches, maxBytes)
	if rpcErr != nil || startErr != nil {
		t.Fatalf("grepRipgrep: rpcErr=%+v startErr=%v", rpcErr, startErr)
	}
	return res
}

func TestGrepRipgrep_ReturnsPathLineAndTextWithSummaryTotals(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{
		"a.txt":     "alpha\nneedle one\r\nbeta\n",
		"sub/b.txt": "needle two",
		"none.txt":  "zzz\n",
	})
	res := runRipgrep(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{
		{filepath.Join(root, "a.txt"), 2, "needle one"},
		{filepath.Join(root, "sub", "b.txt"), 1, "needle two"},
	}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
	if res.Backend != "ripgrep" || res.Truncated || res.FilesScanned != 3 || res.BytesScanned != 23+10+4 {
		t.Fatalf("result = %+v, want ripgrep, not truncated, 3 files, 37 bytes from the summary (includes the non-matching file)", res)
	}
}

func TestGrepRipgrep_LongLineIsCutAtRuneBoundary(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "x" + strings.Repeat("é", 300) + "\n"})
	res := runRipgrep(t, root, "x", "", 10, 1<<20)
	if len(res.Matches) != 1 || !res.Matches[0].TextTruncated || res.Matches[0].Text != "x"+strings.Repeat("é", 255) {
		t.Fatalf("matches = %+v, want one 511-byte cut text", res.Matches)
	}
}

func TestGrepRipgrep_MaxMatchesTruncatesOnlyWhenMoreExist(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "n\nn\nn\n"})

	res := runRipgrep(t, root, "n", "", 3, 1<<20)
	if len(res.Matches) != 3 || res.Truncated {
		t.Fatalf("at cap: %d matches truncated=%v, want 3 false", len(res.Matches), res.Truncated)
	}
	res = runRipgrep(t, root, "n", "", 2, 1<<20)
	if len(res.Matches) != 2 || !res.Truncated || res.TruncatedBy != "max_matches" {
		t.Fatalf("over cap: %d matches truncated=%v by=%q, want 2 true max_matches", len(res.Matches), res.Truncated, res.TruncatedBy)
	}
}

func TestGrepRipgrep_ByteCapReportsTruncation(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "match\n", "b.txt": "match\n"})
	res := runRipgrep(t, root, "match", "", 100, 5)
	if !res.Truncated || res.TruncatedBy != "max_bytes_scanned" {
		t.Fatalf("result = %+v, want max_bytes_scanned truncation", res)
	}
}

func TestGrepRipgrep_SkipsBinaryAndDoesNotFollowSymlinks(t *testing.T) {
	root := tempRoot(t)
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"secret.txt": "needle\n"})
	writeTree(t, root, map[string]string{"bin.dat": "\x00needle\n", "real.txt": "needle\n"})
	mustSymlink(t, outside, filepath.Join(root, "linkdir"))
	mustSymlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(root, "link.txt"))

	res := runRipgrep(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "real.txt"), 1, "needle"}}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

func TestGrepRipgrep_UnreadableFileIsSkippedWithoutError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced here")
	}
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"locked.txt": "needle\n", "ok.txt": "needle\n"})
	if err := os.Chmod(filepath.Join(root, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}
	res := runRipgrep(t, root, "needle", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "ok.txt"), 1, "needle"}}
	if got := hits(res); !reflect.DeepEqual(got, want) || res.Truncated {
		t.Fatalf("hits = %v truncated=%v, want %v", got, res.Truncated, want)
	}
}

// The documented backend differences: ripgrep honors ignore files and skips
// hidden files, and its glob is an override that includes them.
func TestGrepRipgrep_HonorsIgnoreAndHiddenRulesUnlikeBuiltin(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{
		".ignore":     "ignored.txt\n",
		"ignored.txt": "needle\n",
		".hidden.txt": "needle\n",
		"visible.txt": "needle\n",
	})
	visible := filepath.Join(root, "visible.txt")

	rg := runRipgrep(t, root, "needle", "", 100, 1<<20)
	if got := hits(rg); !reflect.DeepEqual(got, []grepHit{{visible, 1, "needle"}}) {
		t.Fatalf("ripgrep hits = %v, want only the visible file", got)
	}
	builtin := runBuiltin(t, root, "needle", "", 100, 1<<20)
	if len(builtin.Matches) != 3 {
		t.Fatalf("builtin hits = %v, want ignored, hidden and visible files", hits(builtin))
	}
	withGlob := runRipgrep(t, root, "needle", "*.txt", 100, 1<<20)
	if len(withGlob.Matches) != 3 {
		t.Fatalf("ripgrep with glob hits = %v, want the glob to include ignored and hidden files", hits(withGlob))
	}
}

func TestGrepRipgrep_InputsAreDataNotOptions(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "see --files here\n", "b.txt": "other\n"})

	res := runRipgrep(t, root, "--files", "", 100, 1<<20)
	want := []grepHit{{filepath.Join(root, "a.txt"), 1, "see --files here"}}
	if got := hits(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("hits = %v, want %v (a pattern that looks like an option is data)", got, want)
	}
}

func TestGrepRipgrep_ConfigFileEnvironmentIsIgnored(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{".ignore": "ignored.txt\n", "ignored.txt": "needle\n", "ok.txt": "needle\n"})
	config := filepath.Join(t.TempDir(), "rgrc")
	if err := os.WriteFile(config, []byte("--no-ignore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RIPGREP_CONFIG_PATH", config)

	res := runRipgrep(t, root, "needle", "", 100, 1<<20)
	if got := hits(res); !reflect.DeepEqual(got, []grepHit{{filepath.Join(root, "ok.txt"), 1, "needle"}}) {
		t.Fatalf("hits = %v, want the config file's --no-ignore to have no effect", got)
	}
}

func TestGrepRipgrep_BadRegexIsInvalidRequest(t *testing.T) {
	rg := requireRipgrep(t)
	_, rpcErr, startErr := grepRipgrep(context.Background(), rg, t.TempDir(), "(", "", 10, 1<<20)
	if startErr != nil || rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || !strings.HasPrefix(rpcErr.Message, "rg: regex parse error") {
		t.Fatalf("rpcErr=%+v startErr=%v, want invalid_request carrying ripgrep's regex parse error", rpcErr, startErr)
	}
}

func TestGrepRipgrep_MissingExecutableIsStartError(t *testing.T) {
	_, rpcErr, startErr := grepRipgrep(context.Background(), filepath.Join(t.TempDir(), "no-such-rg"), t.TempDir(), "x", "", 10, 1<<20)
	if rpcErr != nil || !errors.Is(startErr, errRipgrepStart) {
		t.Fatalf("rpcErr=%+v startErr=%v, want errRipgrepStart", rpcErr, startErr)
	}
}

func TestLookupRipgrep_EmptyPathIsNotFound(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if path, err := lookupRipgrep(); err == nil {
		t.Fatalf("lookupRipgrep() = %q, want an error with an empty PATH", path)
	}
}

// fakeRipgrep writes a shell script that prints events and then either exits
// with the given code or, when hang is set, sleeps until it is killed.
func fakeRipgrep(t *testing.T, events []string, stderrText string, exitCode int, hang bool) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake ripgrep scripts need a POSIX shell")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(strings.Join(events, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Tests may point PATH at the fake's own directory, so restore a usable one.
	script := "#!/bin/sh\nPATH=/usr/bin:/bin\ncat '" + filepath.Join(dir, "events") + "'\n"
	if stderrText != "" {
		script += "echo '" + stderrText + "' >&2\n"
	}
	if hang {
		script += "exec sleep 30\n"
	} else {
		script += fmt.Sprintf("exit %d\n", exitCode)
	}
	path := filepath.Join(dir, "rg")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func rgMatchEvent(path string, line int, text string) string {
	return mustEvent(map[string]any{"type": "match", "data": map[string]any{
		"path": map[string]any{"text": path}, "lines": map[string]any{"text": text + "\n"}, "line_number": line,
	}})
}

func rgEndEvent(path string, bytesSearched int64) string {
	return mustEvent(map[string]any{"type": "end", "data": map[string]any{
		"path": map[string]any{"text": path}, "stats": map[string]any{"bytes_searched": bytesSearched},
	}})
}

func rgSummaryEvent(bytesSearched int64, searches int) string {
	return mustEvent(map[string]any{"type": "summary", "data": map[string]any{
		"stats": map[string]any{"bytes_searched": bytesSearched, "searches": searches},
	}})
}

func mustEvent(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func runFake(t *testing.T, rg string, maxMatches, maxBytes int64) (ContentGrepResult, *proto.RPCError, time.Duration) {
	t.Helper()
	start := time.Now()
	res, rpcErr, startErr := grepRipgrep(context.Background(), rg, t.TempDir(), "x", "", maxMatches, maxBytes)
	if startErr != nil {
		t.Fatalf("startErr = %v", startErr)
	}
	return res, rpcErr, time.Since(start)
}

func TestGrepRipgrep_KillsProcessAfterOneExtraMatch(t *testing.T) {
	events := []string{rgMatchEvent("/r/a", 1, "m1"), rgMatchEvent("/r/a", 2, "m2"), rgMatchEvent("/r/a", 3, "m3")}
	res, rpcErr, took := runFake(t, fakeRipgrep(t, events, "", 0, true), 2, 1<<20)
	if rpcErr != nil || len(res.Matches) != 2 || !res.Truncated || res.TruncatedBy != "max_matches" {
		t.Fatalf("res=%+v rpcErr=%+v, want 2 matches truncated by max_matches", res, rpcErr)
	}
	if took > 10*time.Second {
		t.Fatalf("took %v, want the sleeping process killed promptly", took)
	}
}

func TestGrepRipgrep_KillsProcessAfterByteCapIsCrossed(t *testing.T) {
	events := []string{rgMatchEvent("/r/a", 1, "m1"), rgEndEvent("/r/a", 100)}
	res, rpcErr, took := runFake(t, fakeRipgrep(t, events, "", 0, true), 10, 50)
	if rpcErr != nil || !res.Truncated || res.TruncatedBy != "max_bytes_scanned" || res.BytesScanned != 100 || res.FilesScanned != 1 || len(res.Matches) != 1 {
		t.Fatalf("res=%+v rpcErr=%+v, want max_bytes_scanned with the running end totals", res, rpcErr)
	}
	if took > 10*time.Second {
		t.Fatalf("took %v, want the sleeping process killed promptly", took)
	}
}

func TestGrepRipgrep_TimeoutKillsProcessAndKeepsResultsSoFar(t *testing.T) {
	old := searchTimeout
	searchTimeout = 300 * time.Millisecond
	t.Cleanup(func() { searchTimeout = old })
	res, rpcErr, took := runFake(t, fakeRipgrep(t, []string{rgMatchEvent("/r/a", 1, "m1")}, "", 0, true), 10, 1<<20)
	if rpcErr != nil || len(res.Matches) != 1 || !res.Truncated || res.TruncatedBy != "timeout" {
		t.Fatalf("res=%+v rpcErr=%+v, want the match found so far and timeout", res, rpcErr)
	}
	if took > 10*time.Second {
		t.Fatalf("took %v, want the process killed at the timeout", took)
	}
}

func TestGrepRipgrep_CancelledContextIsTimeout(t *testing.T) {
	rg := fakeRipgrep(t, nil, "", 0, true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	res, rpcErr, startErr := grepRipgrep(ctx, rg, t.TempDir(), "x", "", 10, 1<<20)
	if startErr != nil || rpcErr != nil || !res.Truncated || res.TruncatedBy != "timeout" {
		t.Fatalf("res=%+v rpcErr=%+v startErr=%v, want timeout truncation", res, rpcErr, startErr)
	}
}

func TestGrepRipgrep_ExitCodeHandling(t *testing.T) {
	summary := []string{rgSummaryEvent(0, 0)}
	cases := []struct {
		name    string
		stderr  string
		exit    int
		code    string
		message string
	}{
		{"no matches", "", 1, "", ""},
		{"unreadable paths only", "", 2, "", ""},
		{"regex error", "rg: regex parse error: boom", 2, proto.ErrInvalidRequest, "rg: regex parse error: boom"},
		{"glob error", "rg: error parsing glob [: bad", 2, proto.ErrInvalidRequest, "rg: error parsing glob [: bad"},
		{"other failure", "something broke", 2, proto.ErrInternal, "ripgrep: something broke"},
		{"unexpected exit code", "", 3, proto.ErrInternal, "ripgrep exited with code 3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, rpcErr, _ := runFake(t, fakeRipgrep(t, summary, tc.stderr, tc.exit, false), 10, 1<<20)
			if tc.code == "" {
				if rpcErr != nil || res.Truncated {
					t.Fatalf("res=%+v rpcErr=%+v, want success", res, rpcErr)
				}
				return
			}
			if rpcErr == nil || rpcErr.Code != tc.code || rpcErr.Message != tc.message {
				t.Fatalf("rpcErr = %+v, want %s %q", rpcErr, tc.code, tc.message)
			}
		})
	}
}

func TestGrepRipgrep_OversizedEventIsDiscardedAndLaterEventsStillRead(t *testing.T) {
	huge := rgMatchEvent("/r/a", 1, strings.Repeat("a", ripgrepMaxEvent+10))
	events := []string{huge, rgMatchEvent("/r/a", 2, "after")}
	res, rpcErr, _ := runFake(t, fakeRipgrep(t, events, "", 0, false), 10, 1<<20)
	want := []grepHit{{"/r/a", 2, "after"}}
	if rpcErr != nil || !reflect.DeepEqual(hits(res), want) {
		t.Fatalf("hits=%v rpcErr=%+v, want %v", hits(res), rpcErr, want)
	}
}

func TestGrepRipgrep_LineOverCapIsDropped(t *testing.T) {
	events := []string{rgMatchEvent("/r/a", 1, strings.Repeat("a", searchLineCap+1)), rgMatchEvent("/r/a", 2, "short")}
	res, _, _ := runFake(t, fakeRipgrep(t, events, "", 0, false), 10, 1<<20)
	if want := []grepHit{{"/r/a", 2, "short"}}; !reflect.DeepEqual(hits(res), want) {
		t.Fatalf("hits = %v, want %v", hits(res), want)
	}
}

func TestGrepRipgrep_DollarMatchesBeforeCRLikeBuiltin(t *testing.T) {
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "needle\r\nother\r\n"})
	want := []grepHit{{filepath.Join(root, "a.txt"), 1, "needle"}}
	if got := hits(runRipgrep(t, root, `needle$`, "", 10, 1<<20)); !reflect.DeepEqual(got, want) {
		t.Fatalf("ripgrep hits = %v, want %v", got, want)
	}
	if got := hits(runBuiltin(t, root, `needle$`, "", 10, 1<<20)); !reflect.DeepEqual(got, want) {
		t.Fatalf("builtin hits = %v, want %v", got, want)
	}
}

func TestGrepRipgrep_ProcessKilledBySignalIsAnError(t *testing.T) {
	rg := fakeRipgrep(t, []string{rgSummaryEvent(0, 0)}, "", 0, false)
	if err := os.WriteFile(rg, []byte("#!/bin/sh\nkill -9 $$\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, rpcErr, _ := runFake(t, rg, 10, 1<<20)
	if rpcErr == nil || rpcErr.Code != proto.ErrInternal || !strings.HasPrefix(rpcErr.Message, "ripgrep was terminated: ") {
		t.Fatalf("rpcErr = %+v, want internal_error: ripgrep was terminated", rpcErr)
	}
}
