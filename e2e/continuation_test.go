package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fileReadOut struct {
	ContentBase64 string `json:"content_base64"`
	Size          int64  `json:"size"`
	Offset        int64  `json:"offset"`
	HasMore       bool   `json:"has_more"`
}

func (h *harness) readFile(t *testing.T, path string, offset, maxBytes int64) (fileReadOut, []byte) {
	t.Helper()
	var out fileReadOut
	h.callTool(t, "file_read", map[string]any{"device_id": "e2e-device", "path": path, "offset": offset, "max_bytes": maxBytes}, &out)
	data, err := base64.StdEncoding.DecodeString(out.ContentBase64)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out, data
}

func TestE2E_RangedReadAndAtomicWrite(t *testing.T) {
	h := newHarness(t)
	path := filepath.Join(t.TempDir(), "big.log")
	content := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MiB
	sum := sha256.Sum256(content)

	h.callTool(t, "file_write", map[string]any{
		"device_id": "e2e-device", "path": path,
		"content_base64":  base64.StdEncoding.EncodeToString(content),
		"expected_sha256": hex.EncodeToString(sum[:]),
	}, &struct{}{})

	const tail = 25 << 10
	out, data := h.readFile(t, path, int64(len(content))-tail, tail)
	if out.Size != int64(len(content)) || out.HasMore || !bytes.Equal(data, content[len(content)-tail:]) {
		t.Fatalf("tail read: size=%d has_more=%v bytes=%d, want the last 25 KiB of a %d byte file", out.Size, out.HasMore, len(data), len(content))
	}

	first, data := h.readFile(t, path, 0, 4096)
	if first.Size != int64(len(content)) || !first.HasMore || len(data) != 4096 {
		t.Fatalf("first page: %+v with %d bytes, want size %d, has_more and 4096 bytes", first, len(data), len(content))
	}

	res, err := h.mcpClient.CallTool(context.Background(), &mcp.CallToolParams{Name: "file_write", Arguments: map[string]any{
		"device_id": "e2e-device", "path": path,
		"content_base64":  base64.StdEncoding.EncodeToString([]byte("replacement")),
		"expected_sha256": strings.Repeat("0", 64),
	}})
	if err != nil {
		t.Fatalf("CallTool file_write: %v", err)
	}
	var message string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			message += tc.Text
		}
	}
	if !res.IsError || !strings.Contains(message, "checksum_mismatch") {
		t.Fatalf("file_write with a wrong digest: IsError=%v message=%q, want checksum_mismatch", res.IsError, message)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, content) {
		t.Fatalf("target changed after a rejected write: err=%v len=%d", err, len(after))
	}
}

// stubJournalctl puts a fake journalctl on PATH that serves five entries and
// understands only --after-cursor=c<n> and --lines=+<n>.
func stubJournalctl(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("journal_query reads the Event Log on Windows")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
after=0; n=100
for a in "$@"; do
  case "$a" in
    --after-cursor=c*) after=${a#--after-cursor=c};;
    --lines=+*) n=${a#--lines=+};;
  esac
done
i=$((after+1)); last=$after; count=0
while [ $i -le 5 ] && [ $count -lt $n ]; do echo "entry$i"; last=$i; i=$((i+1)); count=$((count+1)); done
echo "-- cursor: c$last"
`
	if err := os.WriteFile(filepath.Join(dir, "journalctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestE2E_JournalQueryContinuation(t *testing.T) {
	stubJournalctl(t)
	h := newHarness(t)

	type page struct {
		Stdout     string `json:"stdout"`
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	}
	args := map[string]any{"device_id": "e2e-device", "unit": "demo.service", "lines": 2, "order": "oldest"}
	var got []string
	for pages := 0; ; pages++ {
		if pages > 5 {
			t.Fatal("paging did not terminate")
		}
		var p page
		h.callTool(t, "journal_query", args, &p)
		got = append(got, strings.Fields(p.Stdout)...)
		if !p.HasMore {
			break
		}
		args = map[string]any{"device_id": "e2e-device", "unit": "demo.service", "lines": 2, "cursor": p.NextCursor}
	}
	if want := "entry1 entry2 entry3 entry4 entry5"; strings.Join(got, " ") != want {
		t.Fatalf("entries = %q, want %q", strings.Join(got, " "), want)
	}
}
