package agent

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

type fakeTmuxResult struct {
	stdout   string
	stderr   string
	exit     int
	timedOut bool
	rpcErr   *proto.RPCError
}

type fakeTmux struct {
	t       *testing.T
	calls   [][]string
	results []fakeTmuxResult
}

func (f *fakeTmux) run(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
	f.t.Helper()
	if cmd.name != "tmux" {
		f.t.Errorf("executable = %q, want tmux", cmd.name)
	}
	f.calls = append(f.calls, cmd.args)
	if len(f.results) == 0 {
		f.t.Errorf("unexpected tmux call %q", cmd.args)
		return ReadQueryResult{}, &proto.RPCError{Code: proto.ErrInternal, Message: "unexpected call"}
	}
	next := f.results[0]
	f.results = f.results[1:]
	if next.rpcErr != nil {
		return ReadQueryResult{}, next.rpcErr
	}
	if next.timedOut {
		return ReadQueryResult{TimedOut: true}, nil
	}
	exit := next.exit
	return ReadQueryResult{Stdout: next.stdout, Stderr: next.stderr, ExitCode: &exit}, nil
}

func newFakeTmuxHandlers(t *testing.T, results ...fakeTmuxResult) (*TmuxHandlers, *fakeTmux) {
	fake := &fakeTmux{t: t, results: results}
	return &TmuxHandlers{runCommand: fake.run, goos: "linux"}, fake
}

const paneListFormat = "#{pane_id} #{pane_dead}"

func TestTmuxSend_SendsTextAndKeysAsSeparateExactSteps(t *testing.T) {
	h, fake := newFakeTmuxHandlers(t,
		fakeTmuxResult{stdout: "%1 0\n%2 0\n"},
		fakeTmuxResult{}, fakeTmuxResult{}, fakeTmuxResult{},
	)
	params := TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{
		{Text: "echo a\necho b"}, {Key: "Enter"}, {Text: "-n x"},
	}}
	got, rpcErr := h.Send(context.Background(), mustMarshal(t, params))
	if rpcErr != nil {
		t.Fatalf("Send: %+v", rpcErr)
	}
	if got != (TmuxSendResult{StepsSent: 3}) {
		t.Fatalf("result = %+v, want 3 steps sent", got)
	}
	want := [][]string{
		{"-N", "list-panes", "-a", "-F", paneListFormat},
		{"-N", "send-keys", "-l", "-t", "%1", "--", "echo a\necho b"},
		{"-N", "send-keys", "-t", "%1", "Enter"},
		{"-N", "send-keys", "-l", "-t", "%1", "--", "-n x"},
	}
	if !reflect.DeepEqual(fake.calls, want) {
		t.Fatalf("tmux calls = %q, want %q", fake.calls, want)
	}
}

func TestTmuxSend_EscapesTrailingSemicolonInText(t *testing.T) {
	for _, tc := range []struct{ text, wantArg string }{
		{"SELECT 1;", `SELECT 1\;`},
		{";", `\;`},
		{`a\;`, `a\\;`},
		{"a;b", "a;b"},
	} {
		h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{stdout: "%1 0\n"}, fakeTmuxResult{})
		if _, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: tc.text}}})); rpcErr != nil {
			t.Fatalf("Send(%q): %+v", tc.text, rpcErr)
		}
		want := []string{"-N", "send-keys", "-l", "-t", "%1", "--", tc.wantArg}
		if got := fake.calls[1]; !reflect.DeepEqual(got, want) {
			t.Fatalf("text %q: argv = %q, want %q", tc.text, got, want)
		}
	}
}

func TestTmuxSend_RejectsInvalidRequestsWithoutCallingTmux(t *testing.T) {
	steps := func(n int) []TmuxSendStep {
		out := make([]TmuxSendStep, n)
		for i := range out {
			out[i] = TmuxSendStep{Key: "Enter"}
		}
		return out
	}
	cases := []struct {
		name   string
		params TmuxSendParams
		want   string
	}{
		{"session selector instead of pane ID", TmuxSendParams{PaneID: "work:0.0", Steps: steps(1)}, "pane_id must be a tmux pane ID"},
		{"empty pane ID", TmuxSendParams{Steps: steps(1)}, "pane_id must be a tmux pane ID"},
		{"no steps", TmuxSendParams{PaneID: "%1"}, "steps must contain between 1 and 64 entries"},
		{"too many steps", TmuxSendParams{PaneID: "%1", Steps: steps(65)}, "steps must contain between 1 and 64 entries"},
		{"neither text nor key", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{}}}, "step 1 must set exactly one non-empty field of text or key"},
		{"both text and key", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "Enter"}, {Text: "a", Key: "Enter"}}}, "step 2 must set exactly one non-empty field of text or key"},
		{"incomplete modifier key", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "C-"}}}, `step 1 key "C-" is not an allowed tmux key name`},
		{"word that tmux would type literally", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "hello"}}}, `step 1 key "hello" is not an allowed tmux key name`},
		{"flag as key", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "-t"}}}, `step 1 key "-t" is not an allowed tmux key name`},
		{"key with trailing command", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "Enter;ls"}}}, `step 1 key "Enter;ls" is not an allowed tmux key name`},
		{"F13 does not exist", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "F13"}}}, `step 1 key "F13" is not an allowed tmux key name`},
		{"NUL in text", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: "a\x00b"}}}, "step 1 text contains a NUL byte"},
		{"oversized step", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: strings.Repeat("a", 16385)}}}, "step 1 text exceeds 16384 bytes"},
		{"oversized total", TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{
			{Text: strings.Repeat("a", 16384)}, {Text: strings.Repeat("a", 16384)}, {Text: strings.Repeat("a", 16384)}, {Text: strings.Repeat("a", 16384)}, {Text: "a"},
		}}, "total text exceeds 65536 bytes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fake := newFakeTmuxHandlers(t)
			_, rpcErr := h.Send(context.Background(), mustMarshal(t, tc.params))
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.want {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.want)
			}
			if len(fake.calls) != 0 {
				t.Fatalf("tmux was called: %q", fake.calls)
			}
		})
	}
}

func TestTmuxSend_AcceptsEveryDocumentedKeyShape(t *testing.T) {
	for _, key := range []string{"Enter", "Escape", "C-c", "M-x", "C-M-a", "S-Tab", "BSpace", "Up", "PageDown", "F1", "F10", "F12", "a", "7"} {
		if !tmuxKeyPattern.MatchString(key) {
			t.Errorf("key %q was rejected", key)
		}
	}
}

func TestTmuxSend_FailsClearlyForMissingOrDeadPaneAndSendsNothing(t *testing.T) {
	cases := []struct {
		name string
		list fakeTmuxResult
		want string
	}{
		{"pane not listed", fakeTmuxResult{stdout: "%1 0\n%3 0\n"}, `pane "%2" does not exist`},
		{"no server", fakeTmuxResult{exit: 1, stderr: "no server running on /tmp/tmux-1000/default"}, `pane "%2" does not exist`},
		{"dead pane", fakeTmuxResult{stdout: "%1 0\n%2 1\n"}, `pane "%2" is dead`},
		{"prefix of another ID is not a match", fakeTmuxResult{stdout: "%22 0\n"}, `pane "%2" does not exist`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fake := newFakeTmuxHandlers(t, tc.list)
			_, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%2", Steps: []TmuxSendStep{{Text: "x"}}}))
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.want {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.want)
			}
			if len(fake.calls) != 1 {
				t.Fatalf("tmux calls = %q, want only the pane listing", fake.calls)
			}
		})
	}
}

func TestTmuxSend_ReportsStepIndexAndProgressOnFailure(t *testing.T) {
	cases := []struct {
		name     string
		failing  fakeTmuxResult
		wantCode string
		wantMsg  string
	}{
		{"non-zero exit", fakeTmuxResult{exit: 1, stderr: "can't find pane: %1\n"}, proto.ErrInternal, "tmux send-keys failed at step 2 (1 of 2 steps sent): can't find pane: %1"},
		{"timeout", fakeTmuxResult{timedOut: true}, proto.ErrTimeout, "tmux send-keys failed at step 2 (1 of 2 steps sent): tmux command timed out"},
		{"runner error keeps its code", fakeTmuxResult{rpcErr: &proto.RPCError{Code: proto.ErrUnsupported, Message: "required host utility is unavailable"}}, proto.ErrUnsupported, "tmux send-keys failed at step 2 (1 of 2 steps sent): required host utility is unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newFakeTmuxHandlers(t, fakeTmuxResult{stdout: "%1 0\n"}, fakeTmuxResult{}, tc.failing)
			_, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: "a"}, {Key: "Enter"}}}))
			if rpcErr == nil || rpcErr.Code != tc.wantCode || rpcErr.Message != tc.wantMsg {
				t.Fatalf("error = %+v, want %s %q", rpcErr, tc.wantCode, tc.wantMsg)
			}
		})
	}
}

func TestTmuxSend_PreCheckFailuresAreReturnedUnchanged(t *testing.T) {
	missing := &proto.RPCError{Code: proto.ErrUnsupported, Message: "required host utility is unavailable"}
	h, _ := newFakeTmuxHandlers(t, fakeTmuxResult{rpcErr: missing})
	_, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: "a"}}}))
	if rpcErr != missing {
		t.Fatalf("error = %+v, want %+v", rpcErr, missing)
	}
	h, _ = newFakeTmuxHandlers(t, fakeTmuxResult{timedOut: true})
	_, rpcErr = h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: "a"}}}))
	if rpcErr == nil || rpcErr.Code != proto.ErrTimeout || rpcErr.Message != "tmux command timed out" {
		t.Fatalf("error = %+v, want timeout", rpcErr)
	}
}

func TestTmuxSend_CanceledContextStopsBeforeFirstStep(t *testing.T) {
	h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{stdout: "%1 0\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, rpcErr := h.Send(ctx, mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: "a"}}}))
	want := "tmux send-keys failed at step 1 (0 of 1 steps sent): request was canceled"
	if rpcErr == nil || rpcErr.Code != proto.ErrTimeout || rpcErr.Message != want {
		t.Fatalf("error = %+v, want timeout %q", rpcErr, want)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("tmux calls = %q, want only the pane listing", fake.calls)
	}
}

func TestTmuxNewSession_BuildsFixedArgvAndParsesIDs(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name   string
		params TmuxNewSessionParams
		want   []string
	}{
		{"default directory", TmuxNewSessionParams{Session: "work"}, []string{"new-session", "-d", "-s", "work", "-P", "-F", "#{session_id} #{pane_id}"}},
		{"with directory", TmuxNewSessionParams{Session: "work-2_a", Cwd: dir}, []string{"new-session", "-d", "-s", "work-2_a", "-c", dir, "-P", "-F", "#{session_id} #{pane_id}"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{exit: 1, stderr: "can't find session: " + tc.params.Session}, fakeTmuxResult{stdout: "$4 %7\n"})
			got, rpcErr := h.NewSession(context.Background(), mustMarshal(t, tc.params))
			if rpcErr != nil {
				t.Fatalf("NewSession: %+v", rpcErr)
			}
			if got != (TmuxNewSessionResult{SessionID: "$4", PaneID: "%7"}) {
				t.Fatalf("result = %+v", got)
			}
			want := [][]string{{"-N", "has-session", "-t", "=" + tc.params.Session}, tc.want}
			if !reflect.DeepEqual(fake.calls, want) {
				t.Fatalf("tmux calls = %q, want %q", fake.calls, want)
			}
		})
	}
}

func TestTmuxNewSession_Rejections(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	cases := []struct {
		name    string
		params  TmuxNewSessionParams
		results []fakeTmuxResult
		want    string
	}{
		{"dot in name", TmuxNewSessionParams{Session: "a.b"}, nil, "session must start with a letter, digit, or underscore and contain only letters, digits, underscores, and hyphens (at most 128 characters)"},
		{"colon in name", TmuxNewSessionParams{Session: "a:b"}, nil, "session must start with a letter, digit, or underscore and contain only letters, digits, underscores, and hyphens (at most 128 characters)"},
		{"leading hyphen", TmuxNewSessionParams{Session: "-x"}, nil, "session must start with a letter, digit, or underscore and contain only letters, digits, underscores, and hyphens (at most 128 characters)"},
		{"empty name", TmuxNewSessionParams{}, nil, "session must start with a letter, digit, or underscore and contain only letters, digits, underscores, and hyphens (at most 128 characters)"},
		{"missing directory", TmuxNewSessionParams{Session: "work", Cwd: missing}, nil, `cwd must be an existing directory not ending in ";"`},
		{"duplicate", TmuxNewSessionParams{Session: "work"}, []fakeTmuxResult{{}}, `session "work" already exists`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, fake := newFakeTmuxHandlers(t, tc.results...)
			_, rpcErr := h.NewSession(context.Background(), mustMarshal(t, tc.params))
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.want {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.want)
			}
			for _, call := range fake.calls {
				if call[0] == "new-session" {
					t.Fatalf("new-session was started: %q", call)
				}
			}
		})
	}
}

func TestTmuxNewSession_FailureModes(t *testing.T) {
	cases := []struct {
		name     string
		create   fakeTmuxResult
		wantCode string
		wantMsg  string
	}{
		{"tmux failure", fakeTmuxResult{exit: 1, stderr: "server exited unexpectedly\n"}, proto.ErrInternal, "tmux new-session failed: server exited unexpectedly"},
		{"duplicate of another session name", fakeTmuxResult{exit: 1, stderr: "duplicate session: other\n"}, proto.ErrInternal, "tmux new-session failed: duplicate session: other"},
		{"lost creation race", fakeTmuxResult{exit: 1, stderr: "duplicate session: work\n"}, proto.ErrInvalidRequest, `session "work" already exists`},
		{"unexpected output", fakeTmuxResult{stdout: "$4\n"}, proto.ErrInternal, `tmux new-session returned unexpected output "$4"`},
		{"empty field", fakeTmuxResult{stdout: "$4 \n"}, proto.ErrInternal, `tmux new-session returned unexpected output "$4"`},
		{"timeout", fakeTmuxResult{timedOut: true}, proto.ErrTimeout, "tmux command timed out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := newFakeTmuxHandlers(t, fakeTmuxResult{exit: 1}, tc.create)
			_, rpcErr := h.NewSession(context.Background(), mustMarshal(t, TmuxNewSessionParams{Session: "work"}))
			if rpcErr == nil || rpcErr.Code != tc.wantCode || rpcErr.Message != tc.wantMsg {
				t.Fatalf("error = %+v, want %s %q", rpcErr, tc.wantCode, tc.wantMsg)
			}
		})
	}
}

func TestTmuxKillSession_TargetsExactlyOneSession(t *testing.T) {
	cases := []struct {
		session string
		target  string
	}{
		{"work", "=work"},
		{"a.b", "=a.b"},
		{"$12", "$12"},
	}
	for _, tc := range cases {
		t.Run(tc.session, func(t *testing.T) {
			h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{})
			got, rpcErr := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: tc.session}))
			if rpcErr != nil {
				t.Fatalf("KillSession: %+v", rpcErr)
			}
			if got != (TmuxKillSessionResult{Session: tc.session}) {
				t.Fatalf("result = %+v", got)
			}
			want := [][]string{{"-N", "kill-session", "-t", tc.target}}
			if !reflect.DeepEqual(fake.calls, want) {
				t.Fatalf("tmux calls = %q, want %q", fake.calls, want)
			}
		})
	}
}

func TestTmuxKillSession_Failures(t *testing.T) {
	h, _ := newFakeTmuxHandlers(t, fakeTmuxResult{exit: 1, stderr: "can't find session: =gone"}, fakeTmuxResult{exit: 1})
	_, rpcErr := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: "gone"}))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != `session "gone" does not exist` {
		t.Fatalf("error = %+v, want invalid_request session does not exist", rpcErr)
	}

	h, _ = newFakeTmuxHandlers(t, fakeTmuxResult{exit: 1, stderr: "server exited unexpectedly"}, fakeTmuxResult{})
	_, rpcErr = h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: "work"}))
	if rpcErr == nil || rpcErr.Code != proto.ErrInternal || rpcErr.Message != "tmux kill-session failed: server exited unexpectedly" {
		t.Fatalf("error = %+v, want internal_error with stderr", rpcErr)
	}

	for _, session := range []string{"work; kill-server", "", "-a", "$", "work\n"} {
		h, fake := newFakeTmuxHandlers(t)
		_, rpcErr = h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: session}))
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "session must be a session name or a session ID such as $1" {
			t.Errorf("KillSession(%q) error = %+v, want invalid_request", session, rpcErr)
		}
		if len(fake.calls) != 0 {
			t.Errorf("KillSession(%q) called tmux: %q", session, fake.calls)
		}
	}
}

func TestTmuxHandlers_RejectUnknownFieldsAndTrailingData(t *testing.T) {
	for _, raw := range []string{
		`{"pane_id":"%1","steps":[{"key":"Enter"}],"command":"rm -rf /"}`,
		`{"pane_id":"%1","steps":[{"key":"Enter","shell":"x"}]}`,
		`{"pane_id":"%1","steps":[{"key":"Enter"}]} {}`,
		`not json`,
	} {
		h, fake := newFakeTmuxHandlers(t)
		if _, rpcErr := h.Send(context.Background(), json.RawMessage(raw)); rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "invalid tmux send parameters" {
			t.Errorf("Send(%s) error = %+v, want invalid_request", raw, rpcErr)
		}
		if len(fake.calls) != 0 {
			t.Errorf("Send(%s) called tmux", raw)
		}
	}
	h, _ := newFakeTmuxHandlers(t)
	if _, rpcErr := h.NewSession(context.Background(), json.RawMessage(`{"session":"a","command":"x"}`)); rpcErr == nil || rpcErr.Message != "invalid tmux new session parameters" {
		t.Errorf("NewSession accepted an unknown field: %+v", rpcErr)
	}
	if _, rpcErr := h.KillSession(context.Background(), json.RawMessage(`{"session":"a","all":true}`)); rpcErr == nil || rpcErr.Message != "invalid tmux kill session parameters" {
		t.Errorf("KillSession accepted an unknown field: %+v", rpcErr)
	}
}

func TestTmuxHandlers_UnsupportedOnWindows(t *testing.T) {
	fake := &fakeTmux{t: t}
	h := &TmuxHandlers{runCommand: fake.run, goos: "windows"}
	calls := map[string]func() *proto.RPCError{
		"send": func() *proto.RPCError {
			_, e := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Key: "Enter"}}}))
			return e
		},
		"new_session": func() *proto.RPCError {
			_, e := h.NewSession(context.Background(), mustMarshal(t, TmuxNewSessionParams{Session: "a"}))
			return e
		},
		"kill_session": func() *proto.RPCError {
			_, e := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: "a"}))
			return e
		},
	}
	for name, call := range calls {
		if rpcErr := call(); rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "tmux is not available on Windows" {
			t.Errorf("%s error = %+v, want unsupported", name, rpcErr)
		}
	}
	if len(fake.calls) != 0 {
		t.Fatalf("tmux was called: %q", fake.calls)
	}
}

// isolatedTmux points tmux at a private socket directory so these tests
// never see or touch the developer's own tmux server.
func isolatedTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	// Unix socket paths are length-limited, so t.TempDir() can be too long.
	dir, err := os.MkdirTemp("", "tmx")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	t.Cleanup(func() {
		_ = exec.Command("tmux", "kill-server").Run()
		_ = os.RemoveAll(dir)
	})
}

func tmuxOutput(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("tmux", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("tmux %q: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func waitForPane(t *testing.T, paneID string, ready func(capture string) bool) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		capture := tmuxOutput(t, "capture-pane", "-p", "-J", "-t", paneID)
		if ready(capture) || time.Now().After(deadline) {
			return capture
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTmuxReal_SendDeliversMultilineTextAndKeys(t *testing.T) {
	isolatedTmux(t)
	tmuxOutput(t, "new-session", "-d", "-s", "probe", "-x", "120", "-y", "30", "cat")
	pane := tmuxOutput(t, "list-panes", "-a", "-F", "#{pane_id}")
	h := NewTmuxHandlers()

	got, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: pane, Steps: []TmuxSendStep{
		{Text: "alpha one\nbeta 'two' \"three\" $HOME"}, {Key: "Enter"}, {Text: "-n gamma"}, {Key: "Enter"}, {Text: "end;"}, {Key: "Enter"},
	}}))
	if rpcErr != nil {
		t.Fatalf("Send: %+v", rpcErr)
	}
	if got != (TmuxSendResult{StepsSent: 6}) {
		t.Fatalf("result = %+v", got)
	}
	capture := waitForPane(t, pane, func(c string) bool { return strings.Contains(c, "end;") })
	for _, line := range []string{"alpha one", `beta 'two' "three" $HOME`, "-n gamma", "end;"} {
		if !strings.Contains(capture, line) {
			t.Errorf("pane capture is missing %q:\n%s", line, capture)
		}
	}
}

func TestTmuxReal_SendToMissingPaneSendsNothingElsewhere(t *testing.T) {
	isolatedTmux(t)
	tmuxOutput(t, "new-session", "-d", "-s", "probe", "-x", "120", "-y", "30", "cat")
	pane := tmuxOutput(t, "list-panes", "-a", "-F", "#{pane_id}")
	before := tmuxOutput(t, "capture-pane", "-p", "-t", pane)
	h := NewTmuxHandlers()

	_, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%99999", Steps: []TmuxSendStep{{Text: "must not arrive"}, {Key: "Enter"}}}))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != `pane "%99999" does not exist` {
		t.Fatalf("error = %+v, want invalid_request pane does not exist", rpcErr)
	}
	time.Sleep(200 * time.Millisecond)
	if after := tmuxOutput(t, "capture-pane", "-p", "-t", pane); after != before {
		t.Fatalf("the live pane received input:\nbefore: %q\nafter:  %q", before, after)
	}

	tmuxOutput(t, "kill-server")
	_, rpcErr = h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: pane, Steps: []TmuxSendStep{{Text: "x"}}}))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != `pane "`+pane+`" does not exist` {
		t.Fatalf("error without a server = %+v, want invalid_request pane does not exist", rpcErr)
	}
}

func TestTmuxReal_DeadPaneIsReportedByPanesAndRejectedBySend(t *testing.T) {
	isolatedTmux(t)
	tmuxOutput(t, "new-session", "-d", "-s", "live", "cat")
	tmuxOutput(t, "set-option", "-g", "remain-on-exit", "on")
	tmuxOutput(t, "new-session", "-d", "-s", "gone", "exit 3")
	deadPane := ""
	deadline := time.Now().Add(3 * time.Second)
	for deadPane == "" && time.Now().Before(deadline) {
		for _, line := range strings.Split(tmuxOutput(t, "list-panes", "-a", "-F", "#{pane_id} #{pane_dead}"), "\n") {
			if fields := strings.Fields(line); len(fields) == 2 && fields[1] == "1" {
				deadPane = fields[0]
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if deadPane == "" {
		t.Fatal("the pane never became dead")
	}

	query := NewReadQueryHandlers()
	for session, wantSuffix := range map[string]string{"live": "\t0", "gone": "\t1"} {
		got, rpcErr := query.Query(context.Background(), mustMarshal(t, ReadQueryParams{Operation: readQueryTmuxPanes, Session: session}))
		if rpcErr != nil {
			t.Fatalf("tmux_panes %s: %+v", session, rpcErr)
		}
		stdout := strings.TrimSpace(got.(ReadQueryResult).Stdout)
		if !strings.HasSuffix(stdout, wantSuffix) {
			t.Errorf("tmux_panes %s = %q, want suffix %q", session, stdout, wantSuffix)
		}
	}

	_, rpcErr := NewTmuxHandlers().Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: deadPane, Steps: []TmuxSendStep{{Text: "x"}}}))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != `pane "`+deadPane+`" is dead` {
		t.Fatalf("error = %+v, want invalid_request pane is dead", rpcErr)
	}
}

func TestTmuxReal_NewAndKillSession(t *testing.T) {
	isolatedTmux(t)
	h := NewTmuxHandlers()
	dir := t.TempDir()

	created, rpcErr := h.NewSession(context.Background(), mustMarshal(t, TmuxNewSessionParams{Session: "work", Cwd: dir}))
	if rpcErr != nil {
		t.Fatalf("NewSession work: %+v", rpcErr)
	}
	work := created.(TmuxNewSessionResult)
	if _, rpcErr := h.NewSession(context.Background(), mustMarshal(t, TmuxNewSessionParams{Session: "wor"})); rpcErr != nil {
		t.Fatalf("NewSession wor: %+v", rpcErr)
	}
	if _, rpcErr := h.NewSession(context.Background(), mustMarshal(t, TmuxNewSessionParams{Session: "work"})); rpcErr == nil || rpcErr.Message != `session "work" already exists` {
		t.Fatalf("duplicate error = %+v", rpcErr)
	}

	panes, rpcErr := NewReadQueryHandlers().Query(context.Background(), mustMarshal(t, ReadQueryParams{Operation: readQueryTmuxPanes, Session: "work"}))
	if rpcErr != nil {
		t.Fatalf("tmux_panes: %+v", rpcErr)
	}
	if stdout := panes.(ReadQueryResult).Stdout; !strings.HasPrefix(stdout, work.PaneID+"\t") {
		t.Fatalf("tmux_panes = %q, want it to list pane %s", stdout, work.PaneID)
	}

	// "wor" is a prefix of "work": killing it must leave "work" alone.
	if _, rpcErr := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: "wor"})); rpcErr != nil {
		t.Fatalf("KillSession wor: %+v", rpcErr)
	}
	if got := tmuxOutput(t, "list-sessions", "-F", "#{session_name}"); got != "work" {
		t.Fatalf("sessions after killing wor = %q, want only work", got)
	}
	if _, rpcErr := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: "wor"})); rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != `session "wor" does not exist` {
		t.Fatalf("second kill error = %+v", rpcErr)
	}
	if _, rpcErr := h.KillSession(context.Background(), mustMarshal(t, TmuxKillSessionParams{Session: work.SessionID})); rpcErr != nil {
		t.Fatalf("KillSession by ID: %+v", rpcErr)
	}
	if out, err := exec.Command("tmux", "list-sessions").CombinedOutput(); err == nil {
		t.Fatalf("sessions remain after killing the last one: %s", out)
	}
}

func sendTextCalls(t *testing.T, text string) [][]string {
	t.Helper()
	h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{stdout: "%1 0\n"}, fakeTmuxResult{}, fakeTmuxResult{}, fakeTmuxResult{})
	if _, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: []TmuxSendStep{{Text: text}}})); rpcErr != nil {
		t.Fatalf("Send: %+v", rpcErr)
	}
	return fake.calls[1:]
}

func TestTmuxSend_SplitsMaxSizeTextIntoChunks(t *testing.T) {
	text := strings.Repeat("a", tmuxMaxTextStepBytes)
	calls := sendTextCalls(t, text)
	want := [][]string{
		{"-N", "send-keys", "-l", "-t", "%1", "--", text[:8192]},
		{"-N", "send-keys", "-l", "-t", "%1", "--", text[8192:]},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("got %d calls with arg lengths %d/%d, want two 8192-byte chunks", len(calls), len(calls[0][6]), len(calls[len(calls)-1][6]))
	}
}

func TestTmuxSend_ChunkBoundaryAt8192Bytes(t *testing.T) {
	if got := len(sendTextCalls(t, strings.Repeat("a", 8192))); got != 1 {
		t.Fatalf("8192 bytes: %d calls, want 1", got)
	}
	calls := sendTextCalls(t, strings.Repeat("a", 8193))
	if len(calls) != 2 || len(calls[0][6]) != 8192 || len(calls[1][6]) != 1 {
		t.Fatalf("8193 bytes: calls = %d, want 2 chunks of 8192 and 1 bytes", len(calls))
	}
}

func TestTmuxSend_ChunksSplitOnRuneBoundaries(t *testing.T) {
	// 8191 ASCII bytes then 3-byte runes: the first rune straddles the 8192 limit.
	text := strings.Repeat("a", 8191) + strings.Repeat("あ", 2000)
	calls := sendTextCalls(t, text)
	var joined strings.Builder
	for _, c := range calls {
		chunk := c[6]
		if !utf8.ValidString(chunk) || len(chunk) > tmuxTextChunkBytes {
			t.Fatalf("chunk of %d bytes, valid=%v", len(chunk), utf8.ValidString(chunk))
		}
		joined.WriteString(chunk)
	}
	if joined.String() != text {
		t.Fatal("concatenated chunks differ from the original text")
	}
	if len(calls[0][6]) != 8191 {
		t.Fatalf("first chunk = %d bytes, want 8191 (cut back before the straddling rune)", len(calls[0][6]))
	}
}

func TestSplitTmuxText_InvalidUTF8CutsAtByteLimit(t *testing.T) {
	text := strings.Repeat("\x80", tmuxTextChunkBytes+1)
	got := splitTmuxText(text)
	if len(got) != 2 || len(got[0]) != tmuxTextChunkBytes || len(got[1]) != 1 {
		t.Fatalf("chunk sizes = %d chunks, want 8192 and 1 bytes", len(got))
	}
}

func TestTmuxSend_EscapesSemicolonEndingAnyChunk(t *testing.T) {
	text := strings.Repeat("a", 8191) + ";" + strings.Repeat("b", 10) + ";"
	calls := sendTextCalls(t, text)
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	if want := strings.Repeat("a", 8191) + `\;`; calls[0][6] != want {
		t.Fatalf("first chunk tail = %q, want escaped semicolon", calls[0][6][8185:])
	}
	if want := strings.Repeat("b", 10) + `\;`; calls[1][6] != want {
		t.Fatalf("second chunk = %q, want %q", calls[1][6], want)
	}
}

func TestTmuxSend_FailingSecondChunkStopsTheStep(t *testing.T) {
	h, fake := newFakeTmuxHandlers(t, fakeTmuxResult{stdout: "%1 0\n"}, fakeTmuxResult{}, fakeTmuxResult{exit: 1, stderr: "command too long\n"}, fakeTmuxResult{})
	steps := []TmuxSendStep{{Text: strings.Repeat("a", tmuxMaxTextStepBytes)}}
	_, rpcErr := h.Send(context.Background(), mustMarshal(t, TmuxSendParams{PaneID: "%1", Steps: steps}))
	want := "tmux send-keys failed at step 1 (0 of 1 steps sent): command too long"
	if rpcErr == nil || rpcErr.Code != proto.ErrInternal || rpcErr.Message != want {
		t.Fatalf("error = %+v, want %s %q", rpcErr, proto.ErrInternal, want)
	}
	if len(fake.calls) != 3 {
		t.Fatalf("tmux calls = %d, want 3 (list, chunk 1, failing chunk 2)", len(fake.calls))
	}
}
