package e2e

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// resolvedTempDir returns a temp directory with symlinks resolved, because the
// search tools report resolved paths (Windows expands 8.3 short names such as
// RUNNER~1).
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// TestE2E_FileSearchAndContentGrep drives both search tools end to end over
// MCP against a real Agent and a real directory tree.
func TestE2E_FileSearchAndContentGrep(t *testing.T) {
	h := newHarness(t)
	root := resolvedTempDir(t)
	for name, content := range map[string]string{
		"a.conf":     "port = 80\nneedle = 1\n",
		"sub/b.conf": "needle = 2\nneedle = 3\n",
		"sub/c.txt":  "needle = 4\n",
	} {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var searchOut struct {
		Matches []struct {
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"matches"`
		Truncated bool `json:"truncated"`
	}
	h.callTool(t, "file_search", map[string]any{"device_id": "e2e-device", "root": root, "name_pattern": "*.conf"}, &searchOut)
	var paths []string
	for _, m := range searchOut.Matches {
		paths = append(paths, m.Path)
	}
	if want := []string{filepath.Join(root, "a.conf"), filepath.Join(root, "sub", "b.conf")}; !reflect.DeepEqual(paths, want) || searchOut.Truncated {
		t.Fatalf("file_search paths = %v truncated=%v, want %v and no truncation", paths, searchOut.Truncated, want)
	}

	var grepOut struct {
		Backend string `json:"backend"`
		Matches []struct {
			Path string `json:"path"`
			Line int    `json:"line"`
			Text string `json:"text"`
		} `json:"matches"`
		Truncated   bool   `json:"truncated"`
		TruncatedBy string `json:"truncated_by"`
	}
	h.callTool(t, "content_grep", map[string]any{
		"device_id": "e2e-device", "root": root, "pattern": `needle = \d`, "backend": "builtin", "max_matches": 2,
	}, &grepOut)
	if grepOut.Backend != "builtin" || len(grepOut.Matches) != 2 || !grepOut.Truncated || grepOut.TruncatedBy != "max_matches" {
		t.Fatalf("content_grep = %+v, want 2 builtin matches truncated by max_matches", grepOut)
	}
	first := grepOut.Matches[0]
	if first.Path != filepath.Join(root, "a.conf") || first.Line != 2 || first.Text != "needle = 1" {
		t.Fatalf("first match = %+v, want a.conf line 2 %q", first, "needle = 1")
	}
}
