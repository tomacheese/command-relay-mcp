package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

const (
	tmuxMaxSteps         = 64
	tmuxMaxTextStepBytes = 16384
	// tmux rejects a send-keys command line of roughly 16 KiB with "command too
	// long"; half of that leaves room for the pane ID and other arguments.
	tmuxTextChunkBytes     = 8192
	tmuxMaxTotalTextBytes  = 65536
	tmuxStderrExcerptBytes = 256
)

var (
	// tmux types any send-keys argument it does not recognise as a key name
	// as literal text, so key names must be checked here rather than by tmux.
	tmuxKeyPattern = regexp.MustCompile(`^(?:[CMS]-){0,3}(?:[A-Za-z0-9]|Enter|Escape|Tab|BTab|BSpace|Space|Up|Down|Left|Right|Home|End|PageUp|PageDown|DC|IC|F(?:[1-9]|1[0-2]))$`)
	// tmux rewrites "." and ":" in a new session name to "_", so they are
	// rejected instead of returning a name that does not round-trip.
	tmuxNewSessionPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,127}$`)
	tmuxSessionIDPattern  = regexp.MustCompile(`^\$[0-9]{1,20}$`)
)

// TmuxSendStep is one input step: exactly one of Text (typed literally) or
// Key (a named key such as Enter or C-c).
type TmuxSendStep struct {
	Text string `json:"text,omitempty"`
	Key  string `json:"key,omitempty"`
}

type TmuxSendParams struct {
	PaneID string         `json:"pane_id"`
	Steps  []TmuxSendStep `json:"steps"`
}

type TmuxSendResult struct {
	StepsSent int `json:"steps_sent"`
}

type TmuxNewSessionParams struct {
	Session string `json:"session"`
	Cwd     string `json:"cwd,omitempty"`
}

type TmuxNewSessionResult struct {
	SessionID string `json:"session_id"`
	PaneID    string `json:"pane_id"`
}

type TmuxKillSessionParams struct {
	Session string `json:"session"`
}

type TmuxKillSessionResult struct {
	Session string `json:"session"`
}

// TmuxHandlers implements the tmux input and session lifecycle methods. Like
// ReadQueryHandlers it never accepts a shell command or executable path: the
// caller supplies a pane ID, key names, literal text, or a session name.
type TmuxHandlers struct {
	runCommand readQueryCommandRunner
	goos       string
}

func NewTmuxHandlers() *TmuxHandlers {
	return &TmuxHandlers{runCommand: runReadQueryCommand, goos: runtime.GOOS}
}

func tmuxUnsupportedOnWindows() *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrUnsupported, Message: "tmux is not available on Windows"}
}

// run starts one tmux command and turns timeouts and runner failures into
// RPC errors; a non-zero tmux exit is left to the caller to interpret.
func (h *TmuxHandlers) run(ctx context.Context, args ...string) (ReadQueryResult, *proto.RPCError) {
	result, rpcErr := h.runCommand(ctx, readQueryCommand{name: "tmux", args: args})
	if rpcErr != nil {
		return result, rpcErr
	}
	if result.TimedOut {
		return result, &proto.RPCError{Code: proto.ErrTimeout, Message: "tmux command timed out"}
	}
	return result, nil
}

func exitedOK(result ReadQueryResult) bool {
	return result.ExitCode != nil && *result.ExitCode == 0
}

func tmuxStderr(result ReadQueryResult) string {
	text := strings.TrimSpace(result.Stderr)
	if len(text) > tmuxStderrExcerptBytes {
		text = strings.ToValidUTF8(text[:tmuxStderrExcerptBytes], "")
	}
	if text == "" && result.ExitCode != nil {
		return fmt.Sprintf("exit code %d with no output", *result.ExitCode)
	}
	return text
}

func internalTmuxError(operation string, result ReadQueryResult) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("tmux %s failed: %s", operation, tmuxStderr(result))}
}

func (h *TmuxHandlers) Send(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	if h.goos == "windows" {
		return nil, tmuxUnsupportedOnWindows()
	}
	var p TmuxSendParams
	if !decodeStrict(raw, &p) {
		return nil, invalidReadQuery("invalid tmux send parameters")
	}
	if rpcErr := validateTmuxSend(p); rpcErr != nil {
		return nil, rpcErr
	}
	if rpcErr := h.requireLivePane(ctx, p.PaneID); rpcErr != nil {
		return nil, rpcErr
	}
	for i, step := range p.Steps {
		if ctx.Err() != nil {
			return nil, tmuxStepError(proto.ErrTimeout, i, len(p.Steps), "request was canceled")
		}
		var calls [][]string
		if step.Key != "" {
			calls = [][]string{{"-N", "send-keys", "-t", p.PaneID, step.Key}}
		} else {
			for _, chunk := range splitTmuxText(step.Text) {
				// tmux reads a trailing ";" in an argument as a command separator.
				if strings.HasSuffix(chunk, ";") {
					chunk = chunk[:len(chunk)-1] + `\;`
				}
				calls = append(calls, []string{"-N", "send-keys", "-l", "-t", p.PaneID, "--", chunk})
			}
		}
		for j, args := range calls {
			if j > 0 && ctx.Err() != nil {
				return nil, tmuxStepError(proto.ErrTimeout, i, len(p.Steps), "request was canceled")
			}
			result, rpcErr := h.run(ctx, args...)
			if rpcErr != nil {
				return nil, tmuxStepError(rpcErr.Code, i, len(p.Steps), rpcErr.Message)
			}
			if !exitedOK(result) {
				return nil, tmuxStepError(proto.ErrInternal, i, len(p.Steps), tmuxStderr(result))
			}
		}
	}
	return TmuxSendResult{StepsSent: len(p.Steps)}, nil
}

// splitTmuxText cuts text into chunks of at most tmuxTextChunkBytes bytes,
// moving each cut back to the start of the rune it would split. When no rune
// start lies within the last UTFMax bytes before the limit (invalid UTF-8), the
// cut stays at the byte limit.
func splitTmuxText(text string) []string {
	var chunks []string
	for len(text) > tmuxTextChunkBytes {
		cut := tmuxTextChunkBytes
		for back := 0; back < utf8.UTFMax; back++ {
			if utf8.RuneStart(text[tmuxTextChunkBytes-back]) {
				cut = tmuxTextChunkBytes - back
				break
			}
		}
		chunks = append(chunks, text[:cut])
		text = text[cut:]
	}
	return append(chunks, text)
}

func tmuxStepError(code string, index, total int, detail string) *proto.RPCError {
	return &proto.RPCError{Code: code, Message: fmt.Sprintf("tmux send-keys failed at step %d (%d of %d steps sent): %s", index+1, index, total, detail)}
}

func validateTmuxSend(p TmuxSendParams) *proto.RPCError {
	if !readQueryPanePattern.MatchString(p.PaneID) {
		return invalidReadQuery("pane_id must be a tmux pane ID")
	}
	if len(p.Steps) < 1 || len(p.Steps) > tmuxMaxSteps {
		return invalidReadQuery(fmt.Sprintf("steps must contain between 1 and %d entries", tmuxMaxSteps))
	}
	total := 0
	for i, step := range p.Steps {
		n := i + 1
		if (step.Text == "") == (step.Key == "") {
			return invalidReadQuery(fmt.Sprintf("step %d must set exactly one non-empty field of text or key", n))
		}
		if step.Key != "" {
			if !tmuxKeyPattern.MatchString(step.Key) {
				return invalidReadQuery(fmt.Sprintf("step %d key %q is not an allowed tmux key name", n, step.Key))
			}
			continue
		}
		switch {
		case len(step.Text) > tmuxMaxTextStepBytes:
			return invalidReadQuery(fmt.Sprintf("step %d text exceeds %d bytes", n, tmuxMaxTextStepBytes))
		case strings.ContainsRune(step.Text, 0):
			return invalidReadQuery(fmt.Sprintf("step %d text contains a NUL byte", n))
		}
		total += len(step.Text)
	}
	if total > tmuxMaxTotalTextBytes {
		return invalidReadQuery(fmt.Sprintf("total text exceeds %d bytes", tmuxMaxTotalTextBytes))
	}
	return nil
}

// requireLivePane checks the exact pane ID against the full pane list:
// display-message exits 0 for a missing pane and send-keys exits 0 for a
// dead one, so neither can be trusted to report the problem.
func (h *TmuxHandlers) requireLivePane(ctx context.Context, paneID string) *proto.RPCError {
	result, rpcErr := h.run(ctx, "-N", "list-panes", "-a", "-F", "#{pane_id} #{pane_dead}")
	if rpcErr != nil {
		return rpcErr
	}
	if exitedOK(result) {
		for _, line := range strings.Split(result.Stdout, "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 || fields[0] != paneID {
				continue
			}
			if fields[1] == "1" {
				return invalidReadQuery(fmt.Sprintf("pane %q is dead", paneID))
			}
			return nil
		}
	}
	return invalidReadQuery(fmt.Sprintf("pane %q does not exist", paneID))
}

func (h *TmuxHandlers) NewSession(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	if h.goos == "windows" {
		return nil, tmuxUnsupportedOnWindows()
	}
	var p TmuxNewSessionParams
	if !decodeStrict(raw, &p) {
		return nil, invalidReadQuery("invalid tmux new session parameters")
	}
	if !tmuxNewSessionPattern.MatchString(p.Session) {
		return nil, invalidReadQuery("session must start with a letter, digit, or underscore and contain only letters, digits, underscores, and hyphens (at most 128 characters)")
	}
	cwd := ""
	if p.Cwd != "" {
		abs, err := validateReadQueryDirectory(p.Cwd)
		if err != nil || strings.HasSuffix(abs, ";") {
			return nil, invalidReadQuery("cwd must be an existing directory not ending in \";\"")
		}
		cwd = abs
	}
	exists, rpcErr := h.run(ctx, "-N", "has-session", "-t", "="+p.Session)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if exitedOK(exists) {
		return nil, invalidReadQuery(fmt.Sprintf("session %q already exists", p.Session))
	}
	args := []string{"new-session", "-d", "-s", p.Session}
	if cwd != "" {
		args = append(args, "-c", cwd)
	}
	args = append(args, "-P", "-F", "#{session_id} #{pane_id}")
	result, rpcErr := h.run(ctx, args...)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if !exitedOK(result) {
		// A concurrent creator can win between has-session and new-session; that is the same client conflict as the pre-check.
		if tmuxStderr(result) == "duplicate session: "+p.Session {
			return nil, invalidReadQuery(fmt.Sprintf("session %q already exists", p.Session))
		}
		return nil, internalTmuxError("new-session", result)
	}
	fields := strings.Fields(result.Stdout)
	if len(fields) != 2 {
		return nil, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("tmux new-session returned unexpected output %q", strings.TrimSpace(result.Stdout))}
	}
	return TmuxNewSessionResult{SessionID: fields[0], PaneID: fields[1]}, nil
}

func (h *TmuxHandlers) KillSession(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	if h.goos == "windows" {
		return nil, tmuxUnsupportedOnWindows()
	}
	var p TmuxKillSessionParams
	if !decodeStrict(raw, &p) {
		return nil, invalidReadQuery("invalid tmux kill session parameters")
	}
	// "=" makes tmux match the name exactly; without it a name can resolve
	// to a different session by prefix or glob.
	var target string
	switch {
	case tmuxSessionIDPattern.MatchString(p.Session):
		target = p.Session
	case readQuerySessionPattern.MatchString(p.Session):
		target = "=" + p.Session
	default:
		return nil, invalidReadQuery("session must be a session name or a session ID such as $1")
	}
	result, rpcErr := h.run(ctx, "-N", "kill-session", "-t", target)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if exitedOK(result) {
		return TmuxKillSessionResult{Session: p.Session}, nil
	}
	if check, checkErr := h.run(ctx, "-N", "has-session", "-t", target); checkErr == nil && !exitedOK(check) {
		return nil, invalidReadQuery(fmt.Sprintf("session %q does not exist", p.Session))
	}
	return nil, internalTmuxError("kill-session", result)
}
