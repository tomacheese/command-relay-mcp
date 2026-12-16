package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

// ElevatedInputServiceArg is the hidden first argument that makes the Agent
// binary run as the elevated input service.
const ElevatedInputServiceArg = "--elevated-input-service"

const (
	// elevatedPipeName is not keyed by session: the service looks the console
	// session up per request.
	elevatedPipeName = `\\.\pipe\command-relay-elevated-input`

	// ElevatedInputEnvSID and ElevatedInputEnvAgentExe are written by the
	// administrator at install time into the service's registry environment,
	// which only administrators can change.
	ElevatedInputEnvSID      = "ELEVATED_INPUT_ALLOWED_SID"
	ElevatedInputEnvAgentExe = "ELEVATED_INPUT_AGENT_EXE"

	elevatedInstallHint = "run `command-relay-agent install-elevated-input` in an elevated prompt"
)

// elevatedOps are the only operations the elevated service serves. window_list
// is read-only and already lists elevated windows without elevation.
var elevatedOps = map[string]bool{
	helperOpWindowFocus:  true,
	helperOpKeyboardSend: true,
	helperOpMouseClick:   true,
}

// checkElevatedRequest rejects any operation outside elevatedOps. The pipe is a
// trust boundary, so the service applies it again to what the Agent sent.
func checkElevatedRequest(req helperRequest) *proto.RPCError {
	if !elevatedOps[req.Op] {
		return invalidScreenParam("operation %q is not served on the elevated path: only %s, %s and %s are", req.Op, helperOpWindowFocus, helperOpKeyboardSend, helperOpMouseClick)
	}
	return nil
}

// wantsElevated reports whether the validated params of an input operation ask
// for the elevated path.
func wantsElevated(params any) bool {
	switch p := params.(type) {
	case proto.WindowFocusParams:
		return p.Elevated
	case proto.KeyboardSendParams:
		return p.Elevated
	case proto.MouseClickParams:
		return p.Elevated
	}
	return false
}

func elevatedUnavailable(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrElevatedInputUnavailable, Message: fmt.Sprintf(format, args...)}
}

// elevatedConfig is the trust configuration of the elevated service.
type elevatedConfig struct {
	AllowedSID string
	AgentExe   string
}

var (
	sidPattern        = regexp.MustCompile(`^S-1-\d+(-\d+)+$`)
	windowsAbsPattern = regexp.MustCompile(`^([A-Za-z]:[\\/]|\\\\)`)
)

// parseElevatedConfig reads the two required values; the service refuses to
// start without a valid configuration instead of serving with a default.
func parseElevatedConfig(getenv func(string) string) (elevatedConfig, error) {
	sid, exe := getenv(ElevatedInputEnvSID), getenv(ElevatedInputEnvAgentExe)
	switch {
	case sid == "":
		return elevatedConfig{}, fmt.Errorf("%s is not set", ElevatedInputEnvSID)
	case !sidPattern.MatchString(sid):
		return elevatedConfig{}, fmt.Errorf("%s is not a SID: %q", ElevatedInputEnvSID, sid)
	case exe == "":
		return elevatedConfig{}, fmt.Errorf("%s is not set", ElevatedInputEnvAgentExe)
	case !windowsAbsPattern.MatchString(exe):
		return elevatedConfig{}, fmt.Errorf("%s is not an absolute path: %q", ElevatedInputEnvAgentExe, exe)
	}
	return elevatedConfig{AllowedSID: sid, AgentExe: exe}, nil
}

// elevatedPipeSDDL grants the pipe to the allowed account and SYSTEM only,
// with no inherited entries.
func elevatedPipeSDDL(allowedSID string) string {
	return "D:P(A;;GA;;;" + allowedSID + ")(A;;GA;;;SY)"
}

// elevatedClientAllowed is the per-connection check of the pipe client. The
// pipe ACL is the boundary against other accounts; the image check keeps the
// service log about the Agent and rejects stray processes of the same account.
func elevatedClientAllowed(clientSID, allowedSID, clientExe, agentExe string) error {
	if !strings.EqualFold(clientSID, allowedSID) {
		return fmt.Errorf("the client runs as %s, not as the allowed account", clientSID)
	}
	if !sameExecutable(clientExe, agentExe) {
		return fmt.Errorf("the client image %q is not the registered Agent %q", clientExe, agentExe)
	}
	return nil
}

// consoleOwnerAllowed refuses to deliver input into a console session that
// belongs to another account (fast user switching) or to nobody. consoleSID is
// empty when nobody is logged on.
func consoleOwnerAllowed(consoleSID, allowedSID string) error {
	switch {
	case consoleSID == "":
		return &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "nobody is logged on to the console session"}
	case !strings.EqualFold(consoleSID, allowedSID):
		return &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the console session belongs to another account than the Agent's: nothing was sent"}
	}
	return nil
}

// Values of elevatedInputInput.Service.
const (
	elevatedServiceNotInstalled = "not_installed"
	elevatedServiceRunning      = "running"
	elevatedServiceOther        = "other"
)

// Values of elevatedInputInput.Pipe.
const (
	elevatedPipeOK           = "ok"
	elevatedPipeAccessDenied = "access_denied"
	elevatedPipeNotFound     = "not_found"
	elevatedPipeNotService   = "not_service"
	elevatedPipeError        = "error"
)

// elevatedPipeReason words a pipe outcome that means the component cannot be
// used, for the probe and for the error of a call.
func elevatedPipeReason(outcome string) string {
	switch outcome {
	case elevatedPipeAccessDenied:
		return "the elevated input component is registered for another account"
	case elevatedPipeNotFound:
		return "the elevated input service is running but its pipe does not exist"
	case elevatedPipeNotService:
		return "the elevated input pipe is not served by the elevated input service"
	}
	return "the elevated input pipe check ended with " + outcome
}

type elevatedInputInput struct {
	LocalSystem bool
	// Session is the interactive_session probe value and SessionReason its reason.
	Session       string
	SessionReason string
	// Service is one of the elevatedService* values; ServiceState names the SCM
	// state when it is elevatedServiceOther, and ServiceErr is set when the
	// SCM query itself failed.
	Service      string
	ServiceState string
	ServiceErr   error
	// ConsoleOwnerErr is the consoleOwnerAllowed result for a console session
	// with a logged-on user.
	ConsoleOwnerErr error
	// Pipe is one of the elevatedPipe* values; PipeErr is set for
	// elevatedPipeError.
	Pipe    string
	PipeErr error
}

// elevatedInputProbe says whether elevated input can be delivered right now.
// It is advisory: available does not promise that a given dialog accepts input.
func elevatedInputProbe(in elevatedInputInput, now time.Time) proto.Probe {
	unavailable := func(reason string) proto.Probe {
		return newProbe(proto.ElevatedInputUnavailable, reason, now)
	}
	switch {
	case in.Session == proto.ProbeUnknown:
		return newProbe(proto.ProbeUnknown, "interactive session unknown: "+in.SessionReason, now)
	case in.LocalSystem:
		return unavailable("the Agent runs as LocalSystem: the elevated input component is for user-account Agents")
	case in.ServiceErr != nil:
		return newProbe(proto.ProbeUnknown, firstLine("query the elevated input service: "+in.ServiceErr.Error(), probeReasonMaxBytes), now)
	case in.Service == elevatedServiceNotInstalled:
		return unavailable("the elevated input component is not installed: " + elevatedInstallHint)
	case in.Service != elevatedServiceRunning:
		return unavailable("the elevated input service is " + in.ServiceState + ", not running")
	case in.Session != proto.SessionConsole:
		return unavailable("the interactive session is " + in.Session + ", and elevated input needs a logged-on console desktop")
	case in.ConsoleOwnerErr != nil:
		return unavailable(firstLine(in.ConsoleOwnerErr.Error(), probeReasonMaxBytes))
	}
	switch in.Pipe {
	case elevatedPipeOK:
		return newProbe(proto.ElevatedInputAvailable, "", now)
	case elevatedPipeAccessDenied, elevatedPipeNotFound, elevatedPipeNotService:
		return unavailable(elevatedPipeReason(in.Pipe))
	}
	err := in.PipeErr
	if err == nil {
		err = errors.New("pipe check failed")
	}
	return newProbe(proto.ProbeUnknown, firstLine("elevated input pipe check failed: "+err.Error(), probeReasonMaxBytes), now)
}

// serviceErrorEnvelope is the response of the elevated service to a request it
// did not run. The two service-only kinds travel as they are; anything else is
// worded like an input failure.
func serviceErrorEnvelope(err error) screenHelperEnvelope {
	var rpc *proto.RPCError
	if errors.As(err, &rpc) && (rpc.Code == proto.ErrElevatedInputUnavailable || rpc.Code == proto.ErrNoInteractiveSession) {
		return screenHelperEnvelope{Error: &screenHelperError{Kind: rpc.Code, Message: rpc.Message}}
	}
	return inputEnvelope(nil, err)
}

// envelopeOutcome names the result of a helper envelope for the service log:
// "ok" or the error kind. It never includes a message, which can echo window
// titles.
func envelopeOutcome(out []byte) string {
	var env screenHelperEnvelope
	if json.Unmarshal(out, &env) != nil {
		return "unreadable_helper_output"
	}
	if env.Error != nil {
		return env.Error.Kind
	}
	return "ok"
}
