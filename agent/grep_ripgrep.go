package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	backendRipgrep    = "ripgrep"
	ripgrepMaxEvent   = 8 << 20
	ripgrepStderrKeep = 4096
	ripgrepWaitDelay  = 2 * time.Second
)

// errRipgrepStart marks a ripgrep process that could not be started, as
// opposed to one that ran and failed.
var errRipgrepStart = errors.New("ripgrep could not be started")

// ripgrepLookup is replaceable so tests can simulate a missing executable.
var ripgrepLookup = lookupRipgrep

// lookupRipgrep treats a result resolved relative to the working directory
// (exec.ErrDot) as not found.
func lookupRipgrep() (string, error) {
	path, err := exec.LookPath("rg")
	if err != nil {
		return "", err
	}
	return path, nil
}

// ripgrepEnv inherits the environment except the config file variable, so a
// host config cannot change results.
func ripgrepEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if key, _, _ := strings.Cut(kv, "="); strings.EqualFold(key, "RIPGREP_CONFIG_PATH") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

type rgText struct {
	Text  string `json:"text"`
	Bytes string `json:"bytes"`
}

func (t rgText) value() string {
	if t.Bytes == "" {
		return t.Text
	}
	decoded, err := base64.StdEncoding.DecodeString(t.Bytes)
	if err != nil {
		return ""
	}
	return string(decoded)
}

type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path       rgText `json:"path"`
		Lines      rgText `json:"lines"`
		LineNumber int    `json:"line_number"`
		Stats      struct {
			BytesSearched int64 `json:"bytes_searched"`
			Searches      int   `json:"searches"`
		} `json:"stats"`
	} `json:"data"`
}

// readRipgrepEvent reads one JSON line, discarding it (oversized = true) when
// it is longer than ripgrepMaxEvent so one huge line is never buffered. The
// final line may come with a non-nil err.
func readRipgrepEvent(br *bufio.Reader, buf []byte) (event []byte, oversized bool, err error) {
	for {
		frag, readErr := br.ReadSlice('\n')
		if !oversized {
			if len(buf)+len(frag) > ripgrepMaxEvent {
				oversized, buf = true, buf[:0]
			} else {
				buf = append(buf, frag...)
			}
		}
		if readErr == bufio.ErrBufferFull {
			continue
		}
		return buf, oversized, readErr
	}
}

// grepRipgrep runs ripgrep with a fixed argument vector built only from
// validated values. The third result is non-nil (wrapping errRipgrepStart)
// only when the process could not be started.
func grepRipgrep(ctx context.Context, rg, root, pattern, glob string, maxMatches, maxBytes int64) (ContentGrepResult, *proto.RPCError, error) {
	result := newGrepResult(backendRipgrep)
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	// --crlf makes $ match before \r\n, as the built-in matcher does after
	// it trims the line terminator.
	args := []string{"--no-config", "--json", "--sort", "path", "--no-messages", "--crlf"}
	if glob != "" {
		args = append(args, "--glob="+glob)
	}
	args = append(args, "--regexp="+pattern, "--", root)

	stderr := &limitedOutput{limit: ripgrepStderrKeep}
	cmd := exec.CommandContext(ctx, rg, args...)
	cmd.Env = ripgrepEnv()
	cmd.WaitDelay = ripgrepWaitDelay
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return result, nil, fmt.Errorf("%w: %v", errRipgrepStart, err)
	}
	if err := cmd.Start(); err != nil {
		return result, nil, fmt.Errorf("%w: %v", errRipgrepStart, err)
	}

	var (
		endBytes    int64
		endFiles    int
		summary     *rgEvent
		stoppedByUs bool
		buf         []byte
	)
	br := bufio.NewReaderSize(stdout, 64<<10)
read:
	for {
		var (
			event     []byte
			oversized bool
			readErr   error
		)
		event, oversized, readErr = readRipgrepEvent(br, buf[:0])
		buf = event
		if !oversized && len(event) > 0 {
			var e rgEvent
			if json.Unmarshal(event, &e) == nil {
				switch e.Type {
				case "match":
					raw := e.Data.Lines.value()
					if len(raw) > searchLineCap {
						break
					}
					if int64(len(result.Matches)) == maxMatches {
						result.truncate(truncatedByMaxMatches)
						stoppedByUs = true
						cancel()
						break read
					}
					text, cut := clampText(trimLineEnd([]byte(raw)))
					result.Matches = append(result.Matches, ContentGrepMatch{Path: e.Data.Path.value(), Line: e.Data.LineNumber, Text: text, TextTruncated: cut})
				case "end":
					endBytes += e.Data.Stats.BytesSearched
					endFiles++
					if endBytes > maxBytes {
						result.truncate(truncatedByMaxBytes)
						stoppedByUs = true
						cancel()
						break read
					}
				case "summary":
					summary = &e
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	result.BytesScanned, result.FilesScanned = endBytes, endFiles

	if stoppedByUs {
		return result, nil, nil
	}
	if ctx.Err() != nil {
		result.truncate(truncatedByTimeout)
		return result, nil, nil
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return result, &proto.RPCError{Code: proto.ErrInternal, Message: "ripgrep: " + waitErr.Error()}, nil
		}
		if exitErr.ExitCode() < 0 {
			return result, &proto.RPCError{Code: proto.ErrInternal, Message: "ripgrep was terminated: " + exitErr.Error()}, nil
		}
		// Exit code 2 with an empty stderr means only that some paths could
		// not be read, which is a skip rather than a failure.
		if msg := strings.TrimSpace(stderr.buffer.String()); exitErr.ExitCode() >= 2 && msg != "" {
			if strings.Contains(msg, "regex parse error") || strings.Contains(msg, "error parsing glob") {
				return result, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: msg}, nil
			}
			return result, &proto.RPCError{Code: proto.ErrInternal, Message: "ripgrep: " + msg}, nil
		} else if exitErr.ExitCode() > 2 {
			return result, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("ripgrep exited with code %d", exitErr.ExitCode())}, nil
		}
	}
	if summary != nil {
		result.BytesScanned, result.FilesScanned = summary.Data.Stats.BytesSearched, summary.Data.Stats.Searches
		if result.BytesScanned > maxBytes {
			result.truncate(truncatedByMaxBytes)
		}
	}
	return result, nil, nil
}
