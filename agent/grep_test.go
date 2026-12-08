package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

func runGrep(t *testing.T, p ContentGrepParams) (ContentGrepResult, *proto.RPCError) {
	t.Helper()
	res, rpcErr := (&FileHandlers{}).Grep(context.Background(), mustMarshal(t, p))
	if rpcErr != nil {
		return ContentGrepResult{}, rpcErr
	}
	return res.(ContentGrepResult), nil
}

func grepFixture(t *testing.T) string {
	t.Helper()
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "needle\n"})
	return root
}

func TestContentGrep_InvalidInputIsInvalidRequest(t *testing.T) {
	root := grepFixture(t)
	cases := []struct {
		name    string
		params  ContentGrepParams
		message string
	}{
		{"empty pattern", ContentGrepParams{Root: root}, "pattern must be 1 to 1024 bytes, got 0"},
		{"long pattern", ContentGrepParams{Root: root, Pattern: strings.Repeat("a", 1025)}, "pattern must be 1 to 1024 bytes, got 1025"},
		{"bad regex", ContentGrepParams{Root: root, Pattern: "("}, "pattern \"(\" is not a valid regular expression: error parsing regexp: missing closing ): `(`"},
		{"bad glob", ContentGrepParams{Root: root, Pattern: "x", Glob: "[a"}, `glob "[a" is not a valid glob: syntax error in pattern`},
		{"slash in glob", ContentGrepParams{Root: root, Pattern: "x", Glob: "a/b"}, `glob "a/b" must not contain any of / \ { } !`},
		{"brace in glob", ContentGrepParams{Root: root, Pattern: "x", Glob: "*.{go,md}"}, `glob "*.{go,md}" must not contain any of / \ { } !`},
		{"negation in glob", ContentGrepParams{Root: root, Pattern: "x", Glob: "!*.go"}, `glob "!*.go" must not contain any of / \ { } !`},
		{"option-like glob", ContentGrepParams{Root: root, Pattern: "x", Glob: "-e foo"}, ""},
		{"unknown backend", ContentGrepParams{Root: root, Pattern: "x", Backend: "grep"}, `backend "grep" must be "auto", "ripgrep" or "builtin"`},
		{"zero max matches", ContentGrepParams{Root: root, Pattern: "x", MaxMatches: int64Ptr(0)}, "max_matches must be between 1 and 1000, got 0"},
		{"huge max matches", ContentGrepParams{Root: root, Pattern: "x", MaxMatches: int64Ptr(1001)}, "max_matches must be between 1 and 1000, got 1001"},
		{"zero max bytes", ContentGrepParams{Root: root, Pattern: "x", MaxBytesScanned: int64Ptr(0)}, "max_bytes_scanned must be between 1 and 1073741824, got 0"},
		{"huge max bytes", ContentGrepParams{Root: root, Pattern: "x", MaxBytesScanned: int64Ptr(1<<30 + 1)}, "max_bytes_scanned must be between 1 and 1073741824, got 1073741825"},
		{"empty root", ContentGrepParams{Pattern: "x"}, "path must not be empty"},
		{"file as root", ContentGrepParams{Root: filepath.Join(root, "a.txt"), Pattern: "x"}, fmt.Sprintf("root %q is not a directory", filepath.Join(root, "a.txt"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := runGrep(t, tc.params)
			if tc.message == "" {
				// "-e foo" is a legal glob for path.Match; it only has to be treated as data.
				if rpcErr != nil {
					t.Fatalf("error = %+v, want a glob that looks like an option accepted as data", rpcErr)
				}
				return
			}
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.message {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.message)
			}
		})
	}
}

func TestContentGrep_OmittedLimitsUseDefaultsAndBuiltinReportsItself(t *testing.T) {
	res, rpcErr := runGrep(t, ContentGrepParams{Root: grepFixture(t), Pattern: "needle", Backend: "builtin"})
	if rpcErr != nil || res.Backend != "builtin" || len(res.Matches) != 1 {
		t.Fatalf("res=%+v rpcErr=%+v, want one match from the builtin backend", res, rpcErr)
	}
}

func TestContentGrep_BackendSelectionWithoutRipgrepOnPath(t *testing.T) {
	root := grepFixture(t)
	t.Setenv("PATH", t.TempDir())

	res, rpcErr := runGrep(t, ContentGrepParams{Root: root, Pattern: "needle"})
	if rpcErr != nil || res.Backend != "builtin" || len(res.Matches) != 1 {
		t.Fatalf("auto: res=%+v rpcErr=%+v, want a fallback to builtin", res, rpcErr)
	}
	_, rpcErr = runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: "ripgrep"})
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || !strings.HasPrefix(rpcErr.Message, "ripgrep backend is not available: ") {
		t.Fatalf("ripgrep: rpcErr = %+v, want unsupported and no fallback", rpcErr)
	}
	res, rpcErr = runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: "builtin"})
	if rpcErr != nil || res.Backend != "builtin" {
		t.Fatalf("builtin: res=%+v rpcErr=%+v, want builtin", res, rpcErr)
	}
}

func TestContentGrep_AutoAndRipgrepUseRipgrepFoundOnPath(t *testing.T) {
	events := []string{rgMatchEvent("/r/fake.txt", 7, "from fake rg"), rgSummaryEvent(5, 1)}
	rg := fakeRipgrep(t, events, "", 0, false)
	t.Setenv("PATH", filepath.Dir(rg))
	root := grepFixture(t)

	for _, backend := range []string{"", "auto", "ripgrep"} {
		res, rpcErr := runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: backend})
		want := []grepHit{{"/r/fake.txt", 7, "from fake rg"}}
		if rpcErr != nil || res.Backend != "ripgrep" || !reflect.DeepEqual(hits(res), want) {
			t.Fatalf("backend %q: res=%+v rpcErr=%+v, want the fake ripgrep's match", backend, res, rpcErr)
		}
	}
	res, rpcErr := runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: "builtin"})
	if rpcErr != nil || res.Backend != "builtin" || res.Matches[0].Path != filepath.Join(root, "a.txt") {
		t.Fatalf("builtin must ignore ripgrep on PATH: res=%+v rpcErr=%+v", res, rpcErr)
	}
}

func TestContentGrep_RipgrepThatStartedIsNeverRetriedOnBuiltin(t *testing.T) {
	rg := fakeRipgrep(t, []string{rgSummaryEvent(0, 0)}, "something broke", 2, false)
	t.Setenv("PATH", filepath.Dir(rg))

	_, rpcErr := runGrep(t, ContentGrepParams{Root: grepFixture(t), Pattern: "needle"})
	if rpcErr == nil || rpcErr.Code != proto.ErrInternal || rpcErr.Message != "ripgrep: something broke" {
		t.Fatalf("rpcErr = %+v, want the ripgrep failure surfaced, not a builtin result", rpcErr)
	}
}

func TestContentGrep_RipgrepThatCannotStartFallsBackOnlyInAuto(t *testing.T) {
	old := ripgrepLookup
	ripgrepLookup = func() (string, error) { return filepath.Join(t.TempDir(), "no-such-rg"), nil }
	t.Cleanup(func() { ripgrepLookup = old })
	root := grepFixture(t)

	res, rpcErr := runGrep(t, ContentGrepParams{Root: root, Pattern: "needle"})
	if rpcErr != nil || res.Backend != "builtin" || len(res.Matches) != 1 {
		t.Fatalf("auto: res=%+v rpcErr=%+v, want builtin after a start failure", res, rpcErr)
	}
	_, rpcErr = runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: "ripgrep"})
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || !strings.Contains(rpcErr.Message, "ripgrep could not be started") {
		t.Fatalf("ripgrep: rpcErr = %+v, want unsupported naming the start failure", rpcErr)
	}
}

func TestContentGrep_AutoUsesRealRipgrepWhenInstalled(t *testing.T) {
	requireRipgrep(t)
	res, rpcErr := runGrep(t, ContentGrepParams{Root: grepFixture(t), Pattern: "needle"})
	if rpcErr != nil || res.Backend != "ripgrep" || len(res.Matches) != 1 {
		t.Fatalf("res=%+v rpcErr=%+v, want ripgrep", res, rpcErr)
	}
}

func TestContentGrep_BothBackendsReturnTheSameFieldsAndTypes(t *testing.T) {
	requireRipgrep(t)
	root := tempRoot(t)
	writeTree(t, root, map[string]string{"a.txt": "needle\n"})

	asMap := func(backend string) map[string]any {
		res, rpcErr := runGrep(t, ContentGrepParams{Root: root, Pattern: "needle", Backend: backend})
		if rpcErr != nil {
			t.Fatalf("%s: %+v", backend, rpcErr)
		}
		var m map[string]any
		if err := jsonRoundTrip(res, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	shape := func(m map[string]any) map[string]string {
		out := map[string]string{}
		for k, v := range m {
			out[k] = typeName(v)
		}
		return out
	}
	rg, bi := asMap("ripgrep"), asMap("builtin")
	if !reflect.DeepEqual(shape(rg), shape(bi)) {
		t.Fatalf("ripgrep shape %v != builtin shape %v", shape(rg), shape(bi))
	}
	rgMatch := rg["matches"].([]any)[0].(map[string]any)
	biMatch := bi["matches"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(rgMatch, biMatch) {
		t.Fatalf("ripgrep match %v != builtin match %v", rgMatch, biMatch)
	}
}

func jsonRoundTrip(in, out any) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func typeName(v any) string { return fmt.Sprintf("%T", v) }
