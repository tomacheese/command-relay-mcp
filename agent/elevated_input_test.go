package agent

import (
	"errors"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestCheckElevatedRequestAllowsOnlyThreeOperations(t *testing.T) {
	for op, want := range map[string]bool{
		helperOpWindowFocus: true, helperOpKeyboardSend: true, helperOpMouseClick: true,
		helperOpWindowList: false, helperOpCapture: false, "": false, "shell": false,
	} {
		err := checkElevatedRequest(helperRequest{Op: op})
		if (err == nil) != want {
			t.Errorf("op %q: err = %+v, allowed want %v", op, err, want)
		}
		if err != nil && err.Code != proto.ErrInvalidRequest {
			t.Errorf("op %q: code = %q, want invalid_request", op, err.Code)
		}
	}
	err := checkElevatedRequest(helperRequest{Op: helperOpWindowList})
	if want := `operation "window_list" is not served on the elevated path: only window_focus, keyboard_send and mouse_click are`; err.Message != want {
		t.Errorf("message = %q, want %q", err.Message, want)
	}
}

func TestWantsElevated(t *testing.T) {
	for name, c := range map[string]struct {
		params any
		want   bool
	}{
		"focus":          {proto.WindowFocusParams{Elevated: true}, true},
		"keyboard":       {proto.KeyboardSendParams{Elevated: true}, true},
		"mouse":          {proto.MouseClickParams{Elevated: true}, true},
		"focus default":  {proto.WindowFocusParams{}, false},
		"window list":    {proto.WindowListParams{}, false},
		"unrelated type": {"x", false},
	} {
		if got := wantsElevated(c.params); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestParseElevatedConfig(t *testing.T) {
	const sid = "S-1-5-21-1111111111-2222222222-3333333333-1001"
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	good, err := parseElevatedConfig(env(map[string]string{ElevatedInputEnvSID: sid, ElevatedInputEnvAgentExe: `C:\Users\u\AppData\Local\command-relay-agent\bin\command-relay-agent.exe`}))
	if err != nil || good.AllowedSID != sid || good.AgentExe != `C:\Users\u\AppData\Local\command-relay-agent\bin\command-relay-agent.exe` {
		t.Fatalf("good config: %+v, %v", good, err)
	}
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"missing sid", map[string]string{ElevatedInputEnvAgentExe: `C:\a.exe`}, "ELEVATED_INPUT_ALLOWED_SID is not set"},
		{"malformed sid", map[string]string{ElevatedInputEnvSID: "alice", ElevatedInputEnvAgentExe: `C:\a.exe`}, `ELEVATED_INPUT_ALLOWED_SID is not a SID: "alice"`},
		{"missing exe", map[string]string{ElevatedInputEnvSID: sid}, "ELEVATED_INPUT_AGENT_EXE is not set"},
		{"relative exe", map[string]string{ElevatedInputEnvSID: sid, ElevatedInputEnvAgentExe: `bin\a.exe`}, `ELEVATED_INPUT_AGENT_EXE is not an absolute path: "bin\\a.exe"`},
	}
	for _, c := range cases {
		if _, err := parseElevatedConfig(env(c.env)); err == nil || err.Error() != c.want {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestElevatedPipeSDDL(t *testing.T) {
	if got, want := elevatedPipeSDDL("S-1-5-21-1-2-3-1001"), "D:P(A;;GA;;;S-1-5-21-1-2-3-1001)(A;;GA;;;SY)"; got != want {
		t.Errorf("sddl = %q, want %q", got, want)
	}
}

func TestElevatedClientAllowed(t *testing.T) {
	const sid, exe = "S-1-5-21-1-2-3-1001", `C:\Users\u\agent.exe`
	if err := elevatedClientAllowed(sid, sid, `c:\users\U\Agent.exe`, exe); err != nil {
		t.Errorf("same account and image: %v", err)
	}
	if err := elevatedClientAllowed("S-1-5-21-1-2-3-1002", sid, exe, exe); err == nil || err.Error() != "the client runs as S-1-5-21-1-2-3-1002, not as the allowed account" {
		t.Errorf("other account: %v", err)
	}
	if err := elevatedClientAllowed(sid, sid, `C:\Temp\evil.exe`, exe); err == nil || err.Error() != `the client image "C:\\Temp\\evil.exe" is not the registered Agent "C:\\Users\\u\\agent.exe"` {
		t.Errorf("other image: %v", err)
	}
}

func TestConsoleOwnerAllowed(t *testing.T) {
	const sid = "S-1-5-21-1-2-3-1001"
	if err := consoleOwnerAllowed(sid, sid); err != nil {
		t.Errorf("same owner: %v", err)
	}
	for name, c := range map[string]struct{ console, msg string }{
		"nobody":     {"", "nobody is logged on to the console session"},
		"other user": {"S-1-5-21-1-2-3-1002", "the console session belongs to another account than the Agent's: nothing was sent"},
	} {
		err := consoleOwnerAllowed(c.console, sid)
		var rpc *proto.RPCError
		if !errors.As(err, &rpc) || rpc.Code != proto.ErrNoInteractiveSession || rpc.Message != c.msg {
			t.Errorf("%s: err = %v, want no_interactive_session %q", name, err, c.msg)
		}
	}
}

func TestElevatedInputProbe(t *testing.T) {
	ownerErr := errors.New("the console session belongs to another account than the Agent's: nothing was sent")
	base := elevatedInputInput{Session: "console", Service: elevatedServiceRunning, Pipe: elevatedPipeOK}
	with := func(f func(*elevatedInputInput)) elevatedInputInput { in := base; f(&in); return in }
	cases := []struct {
		name string
		in   elevatedInputInput
		want proto.Probe
	}{
		{"available", base, proto.Probe{Value: "available"}},
		{"session unknown", with(func(in *elevatedInputInput) { in.Session, in.SessionReason = "unknown", "boom" }), proto.Probe{Value: "unknown", Reason: "interactive session unknown: boom"}},
		{"local system", with(func(in *elevatedInputInput) { in.LocalSystem = true }), proto.Probe{Value: "unavailable", Reason: "the Agent runs as LocalSystem: the elevated input component is for user-account Agents"}},
		{"scm query failed", with(func(in *elevatedInputInput) { in.ServiceErr = errors.New("access denied") }), proto.Probe{Value: "unknown", Reason: "query the elevated input service: access denied"}},
		{"not installed", with(func(in *elevatedInputInput) { in.Service = elevatedServiceNotInstalled }), proto.Probe{Value: "unavailable", Reason: "the elevated input component is not installed: run `command-relay-agent install-elevated-input` in an elevated prompt"}},
		{"stopped", with(func(in *elevatedInputInput) { in.Service, in.ServiceState = elevatedServiceOther, "stopped" }), proto.Probe{Value: "unavailable", Reason: "the elevated input service is stopped, not running"}},
		{"logon screen", with(func(in *elevatedInputInput) { in.Session = "logon_screen" }), proto.Probe{Value: "unavailable", Reason: "the interactive session is logon_screen, and elevated input needs a logged-on console desktop"}},
		{"other user at console", with(func(in *elevatedInputInput) { in.ConsoleOwnerErr = ownerErr }), proto.Probe{Value: "unavailable", Reason: ownerErr.Error()}},
		{"pipe access denied", with(func(in *elevatedInputInput) { in.Pipe = elevatedPipeAccessDenied }), proto.Probe{Value: "unavailable", Reason: "the elevated input component is registered for another account"}},
		{"pipe missing", with(func(in *elevatedInputInput) { in.Pipe = elevatedPipeNotFound }), proto.Probe{Value: "unavailable", Reason: "the elevated input service is running but its pipe does not exist"}},
		{"pipe squatted", with(func(in *elevatedInputInput) { in.Pipe = elevatedPipeNotService }), proto.Probe{Value: "unavailable", Reason: "the elevated input pipe is not served by the elevated input service"}},
		{"pipe error", with(func(in *elevatedInputInput) { in.Pipe, in.PipeErr = elevatedPipeError, errors.New("broken") }), proto.Probe{Value: "unknown", Reason: "elevated input pipe check failed: broken"}},
	}
	for _, c := range cases {
		c.want.MeasuredAt = probeNowText
		if got := elevatedInputProbe(c.in, probeNow); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestServiceErrorEnvelope(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		kind string
	}{
		"unavailable":  {&proto.RPCError{Code: proto.ErrElevatedInputUnavailable, Message: "m"}, proto.ErrElevatedInputUnavailable},
		"no session":   {&proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "m"}, proto.ErrNoInteractiveSession},
		"launch fails": {&proto.RPCError{Code: proto.ErrCaptureFailed, Message: "m"}, proto.ErrInputFailed},
		"invalid":      {&proto.RPCError{Code: proto.ErrInvalidRequest, Message: "m"}, screenKindInvalidRequest},
		"plain error":  {errors.New("boom"), proto.ErrInputFailed},
	} {
		env := serviceErrorEnvelope(c.err)
		if env.Error == nil || env.Error.Kind != c.kind {
			t.Errorf("%s: envelope = %+v, want error kind %q", name, env, c.kind)
		}
	}
}

func TestEnvelopeOutcome(t *testing.T) {
	for out, want := range map[string]string{
		`{"input":{"steps_sent":1}}`:                                    "ok",
		`{"error":{"kind":"target_mismatch","message":"secret title"}}`: "target_mismatch",
		`not json`: "unreadable_helper_output",
	} {
		if got := envelopeOutcome([]byte(out)); got != want {
			t.Errorf("envelopeOutcome(%q) = %q, want %q", out, got, want)
		}
	}
}

func TestMapInputHelperErrorServiceKinds(t *testing.T) {
	for _, kind := range []string{proto.ErrElevatedInputUnavailable, proto.ErrNoInteractiveSession} {
		got := mapInputHelperError(screenHelperError{Kind: kind, Message: "why"})
		if got.Code != kind || got.Message != "why" {
			t.Errorf("kind %q mapped to %+v", kind, got)
		}
	}
}
