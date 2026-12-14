package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	auditCommandLimit = 512
	auditPathLimit    = 1024
	auditClientLimit  = 128

	auditOutcomeSuccess = "success"
	auditOutcomeError   = "error"

	// auditCodeProtocolError marks a JSON-RPC level failure such as an unknown tool.
	auditCodeProtocolError = "protocol_error"
	auditUnknownClient     = "unknown"
)

// AuditRecord is one line of the audit log. Fields are an allowlist: only
// values copied by auditArgs can appear, never the raw tool arguments.
type AuditRecord struct {
	Time             string `json:"time"`
	Client           string `json:"client"`
	Tool             string `json:"tool"`
	DeviceID         string `json:"device_id,omitempty"`
	DurationMs       int64  `json:"duration_ms"`
	Outcome          string `json:"outcome"`
	ErrorCode        string `json:"error_code,omitempty"`
	Command          string `json:"command,omitempty"`
	CommandTruncated bool   `json:"command_truncated,omitempty"`
	Path             string `json:"path,omitempty"`
	DestPath         string `json:"dest_path,omitempty"`
	PaneID           string `json:"pane_id,omitempty"`
	Session          string `json:"session,omitempty"`
}

// auditFields is the part of a record derived from a call's arguments.
type auditFields struct {
	DeviceID         string
	Command          string
	CommandTruncated bool
	Path             string
	DestPath         string
	PaneID           string
	Session          string
}

type auditKind int

const (
	auditCommand auditKind = 1 << iota
	auditPath
	auditMove
	auditRoot
	auditPane
	auditSession
)

// auditToolKinds decides, per tool, which allowlisted arguments are copied.
// A tool missing here gets only device_id, so a new tool's arguments are
// excluded until someone adds it deliberately.
var auditToolKinds = map[string]auditKind{
	"command_exec":      auditCommand,
	"command_read":      auditCommand,
	"process_start":     auditCommand,
	"file_read":         auditPath,
	"file_stat":         auditPath,
	"file_list":         auditPath,
	"file_write":        auditPath,
	"file_upload":       auditPath,
	"file_delete":       auditPath,
	"directory_create":  auditPath,
	"file_move":         auditMove,
	"file_search":       auditRoot,
	"content_grep":      auditRoot,
	"tmux_send":         auditPane,
	"tmux_capture":      auditPane,
	"tmux_wait":         auditPane,
	"tmux_new_session":  auditSession,
	"tmux_kill_session": auditSession,
	"tmux_panes":        auditSession,
}

// auditArgInput decodes only the arguments an audit record may carry.
type auditArgInput struct {
	DeviceID string `json:"device_id"`
	Command  string `json:"command"`
	Path     string `json:"path"`
	From     string `json:"from"`
	To       string `json:"to"`
	Root     string `json:"root"`
	PaneID   string `json:"pane_id"`
	Session  string `json:"session"`
}

// auditArgs extracts the audited fields from raw tool arguments. Unparseable
// or mistyped arguments leave the affected fields empty; they never fail the call.
func auditArgs(tool string, raw json.RawMessage) auditFields {
	var in auditArgInput
	// A type mismatch on one field still fills the others, so the error is ignored.
	_ = json.Unmarshal(raw, &in)

	short := func(s string) string {
		s, _ = truncateUTF8(s, auditPathLimit)
		return s
	}
	out := auditFields{DeviceID: short(in.DeviceID)}
	kind := auditToolKinds[tool]
	switch {
	case kind&auditCommand != 0:
		out.Command, out.CommandTruncated = truncateUTF8(in.Command, auditCommandLimit)
	case kind&auditPath != 0:
		out.Path = short(in.Path)
	case kind&auditMove != 0:
		out.Path, out.DestPath = short(in.From), short(in.To)
	case kind&auditRoot != 0:
		out.Path = short(in.Root)
	case kind&auditPane != 0:
		out.PaneID = short(in.PaneID)
	case kind&auditSession != 0:
		out.Session = short(in.Session)
	}
	return out
}

// truncateUTF8 cuts s to at most limit bytes without splitting a rune.
func truncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// auditClientName returns the self-reported client name. The Gateway runs
// stateless, so there is no handshake and older clients send no client info.
func auditClientName(ci *mcp.Implementation, header http.Header) string {
	name := ""
	if ci != nil {
		name = ci.Name
	}
	if name == "" {
		name = header.Get("User-Agent")
	}
	if name == "" {
		name = auditUnknownClient
	}
	name, _ = truncateUTF8(name, auditClientLimit)
	return name
}

// AuditLog writes audit records, to a file when one is configured and to the
// standard log otherwise.
type AuditLog struct {
	mu   sync.Mutex
	file io.WriteCloser
	// partial is set when a write failed after some bytes reached the file, so the
	// next record must start on a fresh line instead of continuing the broken one.
	partial bool
}

// NewAuditLog opens the audit destination. An empty path selects the
// standard log.
func NewAuditLog(path string) (*AuditLog, error) {
	if path == "" {
		return &AuditLog{}, nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit log %q: %w", path, err)
	}
	return &AuditLog{file: f}, nil
}

// Record writes one line. A failure is logged and never reaches the caller:
// an audit outage must not stop tool calls.
func (a *AuditLog) Record(r AuditRecord) {
	line, err := json.Marshal(r)
	if err != nil {
		log.Printf("gateway: audit: write failed: %v", err)
		return
	}
	if a.file == nil {
		log.Printf("gateway: audit: %s", line)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	line = append(line, '\n')
	if a.partial {
		line = append([]byte{'\n'}, line...)
	}
	n, err := a.file.Write(line)
	if err != nil {
		log.Printf("gateway: audit: write failed: %v", err)
		a.partial = a.partial || n > 0
		return
	}
	a.partial = false
}

func (a *AuditLog) Close() error {
	if a.file == nil {
		return nil
	}
	return a.file.Close()
}

// newAuditRecord builds a record for one finished call. An empty code means success.
func newAuditRecord(start time.Time, duration time.Duration, client, tool string, args json.RawMessage, code string) AuditRecord {
	f := auditArgs(tool, args)
	// A client can send any tool name, including an unknown one, so bound it.
	recordedTool, _ := truncateUTF8(tool, auditClientLimit)
	r := AuditRecord{
		Time: start.UTC().Format(time.RFC3339Nano), Client: client, Tool: recordedTool,
		DeviceID: f.DeviceID, DurationMs: duration.Milliseconds(), Outcome: auditOutcomeSuccess,
		Command: f.Command, CommandTruncated: f.CommandTruncated, Path: f.Path, DestPath: f.DestPath,
		PaneID: f.PaneID, Session: f.Session,
	}
	if code != "" {
		r.Outcome, r.ErrorCode = auditOutcomeError, code
	}
	return r
}

func requestHeader(extra *mcp.RequestExtra) http.Header {
	if extra == nil {
		return nil
	}
	return extra.Header
}

// auditMiddleware records every tools/call after it finishes. batch_call is
// recorded only when it fails as a whole; its calls are recorded by runBatch.
func auditMiddleware(audit *AuditLog) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			start := time.Now()
			res, err := next(ctx, method, req)
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || call.Params == nil {
				return res, err
			}
			code := ""
			if err != nil {
				code = auditCodeProtocolError
			} else if result, ok := res.(*mcp.CallToolResult); ok && result != nil && result.IsError {
				code, _ = classifyToolError(result)
			}
			if call.Params.Name == batchToolName && code == "" {
				return res, err
			}
			client := auditClientName(call.ClientInfo(), requestHeader(call.Extra))
			audit.Record(newAuditRecord(start, time.Since(start), client, call.Params.Name, call.Params.Arguments, code))
			return res, err
		}
	}
}
