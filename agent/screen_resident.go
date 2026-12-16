package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

// ScreenResidentArg is the hidden first argument that makes the Agent binary
// stay resident in the interactive session and serve screen capture and
// window/input requests over a named pipe to the Agent service of the same account.
const ScreenResidentArg = "--screen-capture-resident"

const screenRunValueName = "CommandRelayScreenHelper"

const screenRequestMaxBytes = 1024

const screenHelperNotRegisteredReason = "the screen and input helper is not registered: reinstall the service with --account user"

// screenPipeName is keyed by session so the helper of the console session is
// the only one the Agent talks to.
func screenPipeName(session uint32) string {
	return `\\.\pipe\command-relay-screen-` + strconv.FormatUint(uint64(session), 10)
}

// screenPipeSDDL grants the pipe to the helper's own user and SYSTEM only,
// with no inherited entries.
func screenPipeSDDL(userSID string) string {
	return "D:P(A;;GA;;;" + userSID + ")(A;;GA;;;SY)"
}

func encodeScreenRequest(p screenParams) []byte {
	line, err := json.Marshal(proto.ScreenCaptureParams{Monitor: p.Monitor, MaxWidth: p.MaxWidth, Format: p.Format, Quality: p.Quality})
	if err != nil {
		panic(fmt.Sprintf("encode screen request: %v", err))
	}
	return append(line, '\n')
}

// parseScreenRequest validates one request line read from the pipe. The pipe
// is a trust boundary, so the Agent's own validation is repeated here.
func parseScreenRequest(line []byte) (screenParams, *proto.RPCError) {
	if len(line) > screenRequestMaxBytes {
		return screenParams{}, invalidScreenParam("screen request is %d bytes, above the %d byte limit", len(line), screenRequestMaxBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var params proto.ScreenCaptureParams
	if err := dec.Decode(&params); err != nil {
		return screenParams{}, invalidScreenParam("invalid screen request: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return screenParams{}, invalidScreenParam("invalid screen request: unexpected data after the JSON document")
	}
	p, rpcErr := normalizeScreenParams(params)
	if rpcErr != nil {
		return screenParams{}, rpcErr
	}
	return p, nil
}

func screenRunCommand(exe string) string {
	return `"` + exe + `" ` + ScreenResidentArg
}

func screenRunCommandExe(value string) (string, bool) {
	rest, ok := strings.CutPrefix(value, `"`)
	if !ok {
		return "", false
	}
	exe, suffix, ok := strings.Cut(rest, `" `)
	if !ok || suffix != ScreenResidentArg || exe == "" {
		return "", false
	}
	return exe, true
}

type fileIdentity struct {
	Size    int64
	ModTime time.Time
}

// shouldRestartResident ignores a stat error: the updater renames the binary
// aside before the new one is in place, and that gap is not a replacement.
func shouldRestartResident(start, now fileIdentity, statErr error) bool {
	return statErr == nil && (start.Size != now.Size || !start.ModTime.Equal(now.ModTime))
}

// watchResidentExecutable ends the watch only once restart has succeeded, so a
// failed start leaves the old helper serving and is retried on the next tick.
func watchResidentExecutable(ctx context.Context, exe string, interval time.Duration, restart func() error, stop func()) {
	start, err := statIdentity(exe)
	if err != nil {
		log.Printf("agent: screen helper: cannot watch %s for replacement: %v", exe, err)
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		now, statErr := statIdentity(exe)
		if !shouldRestartResident(start, now, statErr) {
			continue
		}
		if err := restart(); err != nil {
			log.Printf("agent: screen helper: start the replacement helper: %v", err)
			continue
		}
		stop()
		return
	}
}

func statIdentity(path string) (fileIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileIdentity{}, err
	}
	return fileIdentity{Size: info.Size(), ModTime: info.ModTime()}, nil
}

// sameExecutable compares Windows paths, which are case-insensitive.
func sameExecutable(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// screenCaptureReason says why a Windows Agent has no capture path, or
// returns "". A user-account Agent has one only when the logon registration
// points at this executable.
func screenCaptureReason(localSystem bool, runValue string, runValueErr error, exe string) string {
	if localSystem {
		return ""
	}
	if runValueErr != nil {
		return screenHelperNotRegisteredReason
	}
	registered, ok := screenRunCommandExe(runValue)
	if !ok || !sameExecutable(registered, exe) {
		return screenHelperNotRegisteredReason
	}
	return ""
}
