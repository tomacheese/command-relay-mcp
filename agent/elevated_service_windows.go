//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

// Seams so tests can serve requests without a desktop, a console session or a
// second account.
var (
	launchElevatedHelper  = runElevatedHelper
	elevatedConsoleOwner  = consoleUserSID
	elevatedClientDetails = pipeClientIdentity
)

// RunElevatedInputService serves the elevated input pipe until ctx ends. It
// reads its trust configuration from the service environment and refuses to
// start without a valid one.
func RunElevatedInputService(ctx context.Context) error {
	cfg, err := parseElevatedConfig(os.Getenv)
	if err != nil {
		return fmt.Errorf("elevated input service configuration: %w", err)
	}
	return serveElevatedInput(ctx, elevatedPipeName, cfg)
}

func serveElevatedInput(ctx context.Context, pipeName string, cfg elevatedConfig) error {
	pipe, err := createPipeWithRetry(ctx, pipeName, elevatedPipeSDDL(cfg.AllowedSID), residentFirstInstanceRetry)
	if err != nil {
		return err
	}
	if pipe == 0 {
		return nil
	}
	log.Printf("elevated-input: serving %s for %s, Agent image %s", pipeName, cfg.AllowedSID, cfg.AgentExe)
	return serveNamedPipe(ctx, pipe, func() { serveElevatedConnection(pipe, cfg) })
}

const closedWithoutRequest = "closed without a request"

// serveElevatedConnection handles one client. Every request leaves one log
// line with the client, the operation and the outcome; parameters, typed text,
// handles and titles are never logged.
func serveElevatedConnection(pipe windows.Handle, cfg elevatedConfig) {
	started := time.Now()
	var clientPID uint32
	op, outcome := "-", "ok"
	defer func() {
		// The Agent's probe connects and closes without a request every few
		// minutes; that is not a request and would only fill the log.
		if outcome == closedWithoutRequest {
			return
		}
		log.Printf("elevated-input: client_pid=%d op=%s outcome=%s took=%s", clientPID, op, outcome, time.Since(started).Round(time.Millisecond))
	}()

	reply := func(env screenHelperEnvelope) {
		payload, err := json.Marshal(env)
		if err != nil {
			outcome = "encode the response: " + err.Error()
			return
		}
		respondOnPipe(pipe, payload)
	}
	reject := func(err error) {
		env := serviceErrorEnvelope(err)
		outcome = env.Error.Kind
		reply(env)
	}

	pid, sid, exe, err := elevatedClientDetails(pipe)
	clientPID = pid
	if err != nil {
		outcome = "rejected: " + err.Error()
		reply(serviceErrorEnvelope(elevatedUnavailable("the service could not identify the client: %v", err)))
		return
	}
	if err := elevatedClientAllowed(sid, cfg.AllowedSID, exe, cfg.AgentExe); err != nil {
		outcome = "rejected: " + err.Error()
		reply(serviceErrorEnvelope(elevatedUnavailable("the service rejected the client: %v", err)))
		return
	}

	line, err := readScreenRequestLine(pipe, residentReadTimeout)
	if err != nil {
		if isPipeEnd(err) {
			outcome = closedWithoutRequest
		} else {
			outcome = "read the request: " + err.Error()
		}
		return
	}
	req, rpcErr := parseHelperRequest(line)
	if rpcErr == nil {
		rpcErr = checkElevatedRequest(req)
	}
	if rpcErr != nil {
		reject(rpcErr)
		return
	}
	op = req.Op

	session := consoleSessionID()
	if session == noConsoleSession {
		reject(&proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session"})
		return
	}
	consoleSID, err := elevatedConsoleOwner(session)
	if err != nil {
		reject(inputFailed("identify the console user: %v", err))
		return
	}
	if err := consoleOwnerAllowed(consoleSID, cfg.AllowedSID); err != nil {
		reject(err)
		return
	}

	// Not derived from the service's stop context: a forced end of a helper that
	// is typing could leave a modifier key pressed, and the helper bounds itself.
	ctx, cancel := context.WithTimeout(context.Background(), proto.InputOperationTimeout)
	defer cancel()
	out, err := launchElevatedHelper(ctx, session, line)
	if err != nil {
		reject(err)
		return
	}
	outcome = envelopeOutcome(out)
	respondOnPipe(pipe, out)
}

// runElevatedHelper runs one input helper with this service's SYSTEM token
// retargeted to the console session. The helper is the service's own,
// administrator-installed executable.
func runElevatedHelper(ctx context.Context, session uint32, request []byte) ([]byte, error) {
	token, err := systemTokenForSession(session)
	if err != nil {
		return nil, elevatedUnavailable("prepare the SYSTEM token: %v", err)
	}
	defer token.Close()
	return runHelperProcess(ctx, token, []string{InputHelperArg}, request, "input helper")
}

// consoleUserSID is the SID of the user logged on to session, or "" when
// nobody is.
func consoleUserSID(session uint32) (string, error) {
	var token windows.Token
	if err := windows.WTSQueryUserToken(session, &token); err != nil {
		if errors.Is(err, errNoUserToken) {
			return "", nil
		}
		return "", fmt.Errorf("WTSQueryUserToken: %w", err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("read the console user's token: %w", err)
	}
	return user.User.Sid.String(), nil
}

// pipeClientIdentity reports the process, account and executable of the
// client connected to pipe.
func pipeClientIdentity(pipe windows.Handle) (pid uint32, sid, exe string, err error) {
	if err = windows.GetNamedPipeClientProcessId(pipe, &pid); err != nil {
		return 0, "", "", fmt.Errorf("GetNamedPipeClientProcessId: %w", err)
	}
	_, owner, err := processSessionAndOwner(pid)
	if err != nil {
		return pid, "", "", err
	}
	exe, err = processImagePath(pid)
	if err != nil {
		return pid, "", "", fmt.Errorf("read the image path of process %d: %w", pid, err)
	}
	return pid, owner.String(), exe, nil
}
