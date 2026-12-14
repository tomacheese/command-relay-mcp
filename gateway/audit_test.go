package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAuditArgs_ExtractsOnlyAllowlistedFieldsPerTool(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
		want auditFields
	}{
		{"command_exec", "command_exec", `{"device_id":"d1","command":"ls -l","cwd":"/x","env":{"TOKEN":"s3cret"}}`, auditFields{DeviceID: "d1", Command: "ls -l"}},
		{"command_read", "command_read", `{"device_id":"d1","command":"cat /etc/hostname"}`, auditFields{DeviceID: "d1", Command: "cat /etc/hostname"}},
		{"process_start", "process_start", `{"device_id":"d1","command":"sleep 9","env":{"A":"b"}}`, auditFields{DeviceID: "d1", Command: "sleep 9"}},
		{"file_write", "file_write", `{"device_id":"d1","path":"/tmp/a","content_base64":"c2VjcmV0"}`, auditFields{DeviceID: "d1", Path: "/tmp/a"}},
		{"file_read", "file_read", `{"device_id":"d1","path":"/tmp/a"}`, auditFields{DeviceID: "d1", Path: "/tmp/a"}},
		{"file_move", "file_move", `{"device_id":"d1","from":"/a","to":"/b"}`, auditFields{DeviceID: "d1", Path: "/a", DestPath: "/b"}},
		{"file_search", "file_search", `{"device_id":"d1","root":"/srv","name_glob":"*.go"}`, auditFields{DeviceID: "d1", Path: "/srv"}},
		{"content_grep", "content_grep", `{"device_id":"d1","root":"/srv","pattern":"password"}`, auditFields{DeviceID: "d1", Path: "/srv"}},
		{"tmux_send", "tmux_send", `{"device_id":"d1","pane_id":"%3","text":"export K=v"}`, auditFields{DeviceID: "d1", PaneID: "%3"}},
		{"tmux_capture", "tmux_capture", `{"device_id":"d1","pane_id":"%4"}`, auditFields{DeviceID: "d1", PaneID: "%4"}},
		{"tmux_new_session", "tmux_new_session", `{"device_id":"d1","session":"work"}`, auditFields{DeviceID: "d1", Session: "work"}},
		{"tmux_wait", "tmux_wait", `{"device_id":"d1","pane_id":"%5","execution_id":"e"}`, auditFields{DeviceID: "d1", PaneID: "%5"}},
		{"tmux_panes", "tmux_panes", `{"device_id":"d1","session":"s1"}`, auditFields{DeviceID: "d1", Session: "s1"}},
		{"tmux_kill_session", "tmux_kill_session", `{"device_id":"d1","session":"s2"}`, auditFields{DeviceID: "d1", Session: "s2"}},
		{"tmux_sessions has no extras", "tmux_sessions", `{"device_id":"d1","session":"ignored"}`, auditFields{DeviceID: "d1"}},
		{"process_write drops data", "process_write", `{"device_id":"d1","process_id":"p","data":"hunter2"}`, auditFields{DeviceID: "d1"}},
		{"unlisted tool", "future_tool", `{"device_id":"d1","command":"nope","path":"/nope"}`, auditFields{DeviceID: "d1"}},
		{"unparseable arguments", "command_exec", `not json`, auditFields{}},
		{"empty arguments", "devices_list", ``, auditFields{}},
		{"wrong type keeps the rest", "command_exec", `{"device_id":"d1","command":42}`, auditFields{DeviceID: "d1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := auditArgs(tc.tool, json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("auditArgs(%q) = %+v, want %+v", tc.tool, got, tc.want)
			}
		})
	}
}

func TestAuditArgs_TruncatesCommandAndPaths(t *testing.T) {
	raw, _ := json.Marshal(map[string]string{"device_id": "d1", "command": strings.Repeat("a", 600), "path": strings.Repeat("p", 1100)})
	got := auditArgs("command_exec", raw)
	if len(got.Command) != 512 || !got.CommandTruncated {
		t.Fatalf("command len=%d truncated=%v, want 512 and true", len(got.Command), got.CommandTruncated)
	}
	got = auditArgs("file_read", raw)
	if len(got.Path) != 1024 {
		t.Fatalf("path len=%d, want 1024", len(got.Path))
	}
}

func TestTruncateUTF8_CutsOnRuneBoundary(t *testing.T) {
	s := strings.Repeat("あ", 200)
	got, cut := truncateUTF8(s, 512)
	if !cut || got != strings.Repeat("あ", 170) {
		t.Fatalf("got %d bytes cut=%v, want 510 bytes (170 runes) and true", len(got), cut)
	}
	got, cut = truncateUTF8("short", 512)
	if cut || got != "short" {
		t.Fatalf("got %q cut=%v, want unchanged", got, cut)
	}
}

func TestAuditClientName_FallsBackToUserAgentThenUnknown(t *testing.T) {
	h := http.Header{"User-Agent": []string{"curl/8.0"}}
	cases := []struct {
		name string
		ci   *mcp.Implementation
		h    http.Header
		want string
	}{
		{"client info wins", &mcp.Implementation{Name: "claude-code"}, h, "claude-code"},
		{"empty client name falls back", &mcp.Implementation{}, h, "curl/8.0"},
		{"no client info uses user agent", nil, h, "curl/8.0"},
		{"nothing known", nil, nil, "unknown"},
		{"long name truncated", &mcp.Implementation{Name: strings.Repeat("n", 200)}, nil, strings.Repeat("n", 128)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := auditClientName(tc.ci, tc.h); got != tc.want {
				t.Fatalf("auditClientName = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAuditLog_FileAppendsJSONLinesWithMode0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	for _, tool := range []string{"first", "second"} {
		a, err := NewAuditLog(path)
		if err != nil {
			t.Fatal(err)
		}
		a.Record(AuditRecord{Time: "t", Client: "c", Tool: tool, DurationMs: 3, Outcome: "success"})
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"time":"t","client":"c","tool":"first","duration_ms":3,"outcome":"success"}` + "\n" +
		`{"time":"t","client":"c","tool":"second","duration_ms":3,"outcome":"success"}` + "\n"
	if string(data) != want {
		t.Fatalf("file content:\n%s\nwant:\n%s", data, want)
	}
	info, _ := os.Stat(path)
	// Windows does not enforce permission bits, so the mode cannot be asserted there.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestNewAuditLog_UnopenablePathNamesThePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "audit.jsonl")
	_, err := NewAuditLog(path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("err = %v, want it to name %q", err, path)
	}
}

func TestAuditLog_LogDestinationWritesPrefixedLine(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	flags := log.Flags()
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })

	a, err := NewAuditLog("")
	if err != nil {
		t.Fatal(err)
	}
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "devices_list", Outcome: "success"})
	want := `gateway: audit: {"time":"t","client":"c","tool":"devices_list","duration_ms":0,"outcome":"success"}` + "\n"
	if buf.String() != want {
		t.Fatalf("log output %q, want %q", buf.String(), want)
	}
}

func TestAuditLog_WriteErrorIsLoggedNotReturned(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	flags := log.Flags()
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFlags(flags) })

	a, err := NewAuditLog(filepath.Join(t.TempDir(), "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a.Record(AuditRecord{Tool: "x"})
	if !strings.HasPrefix(buf.String(), "gateway: audit: write failed: ") {
		t.Fatalf("log output %q, want a write failed line", buf.String())
	}
}

// shortWriter accepts at most limit bytes of a write and then fails, like a
// write that hits ENOSPC partway through a line.
type shortWriter struct {
	bytes.Buffer
	limit int
}

func (w *shortWriter) Close() error { return nil }

func (w *shortWriter) Write(p []byte) (int, error) {
	if w.limit < 0 {
		return w.Buffer.Write(p)
	}
	n := min(w.limit, len(p))
	w.Buffer.Write(p[:n])
	w.limit = -1
	return n, errors.New("no space left on device")
}

func TestAuditLog_RecordAfterPartialWriteStartsOnFreshLine(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	w := &shortWriter{limit: 10}
	a := &AuditLog{file: w}
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "first", Outcome: "success"})
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "second", Outcome: "success"})
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "third", Outcome: "success"})
	want := `{"time":"t` + "\n" +
		`{"time":"t","client":"c","tool":"second","duration_ms":0,"outcome":"success"}` + "\n" +
		`{"time":"t","client":"c","tool":"third","duration_ms":0,"outcome":"success"}` + "\n"
	if w.String() != want {
		t.Fatalf("file content:\n%q\nwant:\n%q", w.String(), want)
	}
}

func TestAuditLog_RecordAfterZeroByteFailureAddsNoBlankLine(t *testing.T) {
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	w := &shortWriter{limit: 0}
	a := &AuditLog{file: w}
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "first", Outcome: "success"})
	a.Record(AuditRecord{Time: "t", Client: "c", Tool: "second", Outcome: "success"})
	want := `{"time":"t","client":"c","tool":"second","duration_ms":0,"outcome":"success"}` + "\n"
	if w.String() != want {
		t.Fatalf("file content %q, want %q", w.String(), want)
	}
}

func TestNewAuditRecord_BoundsTheToolName(t *testing.T) {
	r := newAuditRecord(time.Unix(0, 0), 0, "c", strings.Repeat("t", 300), nil, "")
	if r.Tool != strings.Repeat("t", 128) {
		t.Fatalf("tool len = %d, want 128", len(r.Tool))
	}
}
