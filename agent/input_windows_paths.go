//go:build windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

// InputHelperArg is the hidden first argument that makes the Agent binary
// run one window or input operation read from stdin, print an envelope to
// stdout and exit. A LocalSystem Agent launches it with the logged-on user's
// token; the request is on stdin because command lines are visible to every
// process through process_snapshot.
const InputHelperArg = "--input-helper"

// platformRunInput executes one window or input operation on the interactive
// desktop, through the resident helper for a user-account Agent and through a
// one-shot helper with the logged-on user's token for LocalSystem. A request
// with elevated set goes to the elevated input service instead.
func platformRunInput(ctx context.Context, op string, params any) (json.RawMessage, error) {
	release, err := acquireDesktop(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	// The operation's clock starts once it holds the gate.
	ctx, cancel := context.WithTimeout(ctx, proto.InputOperationTimeout)
	defer cancel()

	request := encodeInputRequest(op, params)
	started := time.Now()
	elevated := wantsElevated(params)
	var res json.RawMessage
	switch {
	case elevated:
		res, err = inputViaElevated(ctx, request)
	case isLocalSystem():
		res, err = runInputHelperAsUser(ctx, request)
	default:
		res, err = inputViaResident(ctx, request)
	}
	logInputCall(op, elevated, err, time.Since(started))
	return res, err
}

func runInputHelperAsUser(ctx context.Context, request []byte) (json.RawMessage, error) {
	session := windows.WTSGetActiveConsoleSessionId()
	if session == noConsoleSession {
		return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "the machine has no console session"}
	}
	var token windows.Token
	if err := windows.WTSQueryUserToken(session, &token); err != nil {
		if errors.Is(err, errNoUserToken) {
			return nil, &proto.RPCError{Code: proto.ErrNoInteractiveSession, Message: "nobody is logged on to the console session"}
		}
		return nil, &proto.RPCError{Code: proto.ErrInputFailed, Message: "WTSQueryUserToken: " + err.Error()}
	}
	defer token.Close()
	out, err := runHelperProcess(ctx, token, []string{InputHelperArg}, request, "input helper")
	if err != nil {
		return nil, asInputError(err)
	}
	return decodeInputHelperOutput(out)
}

// RunInputHelper is the entry point of the one-shot input helper: args is
// os.Args[1:], starting with InputHelperArg. It returns the process exit code,
// which is 0 whenever an envelope was written.
func RunInputHelper(args []string) int {
	if len(args) != 1 || args[0] != InputHelperArg {
		return 2
	}
	time.AfterFunc(proto.InputHelperDeadline+2*time.Second, func() { os.Exit(3) })
	line, err := io.ReadAll(io.LimitReader(os.Stdin, proto.InputRequestMaxBytes+1))
	var env screenHelperEnvelope
	switch req, rpcErr := parseHelperRequest(line); {
	case err != nil:
		env = inputEnvelope(nil, inputFailed("read the request: %v", err))
	case rpcErr != nil:
		env = inputEnvelope(nil, rpcErr)
	case req.Op == helperOpCapture:
		env = inputEnvelope(nil, invalidScreenParam("the input helper does not serve %q requests", helperOpCapture))
	default:
		res, runErr := inputOnDesktop(req, time.Now().Add(proto.InputHelperDeadline))
		env = inputEnvelope(res, runErr)
	}
	if err := json.NewEncoder(os.Stdout).Encode(env); err != nil {
		return 2
	}
	return 0
}
