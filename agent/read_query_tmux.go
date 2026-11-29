package agent

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"command-relay-mcp/internal/proto"
)

const tmuxCursorPrefix = "t1:"

// parseTmuxCursor returns the row index a cursor resumes at. Rows are counted
// from the oldest retained history row, so an index stays valid until tmux
// evicts or clears history.
func parseTmuxCursor(cursor string) (int, *proto.RPCError) {
	body, ok := strings.CutPrefix(cursor, tmuxCursorPrefix)
	if !ok {
		return 0, invalidReadQuery("cursor is not a tmux_capture cursor")
	}
	row, err := strconv.ParseUint(body, 10, 31)
	if err != nil {
		return 0, invalidReadQuery("cursor is invalid")
	}
	return int(row), nil
}

func parseTmuxPaneSize(output string) (history, height int, rpcErr *proto.RPCError) {
	fields := strings.Fields(output)
	if len(fields) == 2 {
		h, historyErr := strconv.ParseUint(fields[0], 10, 31)
		v, heightErr := strconv.ParseUint(fields[1], 10, 31)
		if historyErr == nil && heightErr == nil {
			return int(h), int(v), nil
		}
	}
	return 0, 0, &proto.RPCError{Code: proto.ErrInternal, Message: fmt.Sprintf("tmux returned an unparsable pane size: %q", output)}
}

func succeeded(result ReadQueryResult) bool {
	return result.ExitCode != nil && *result.ExitCode == 0 && !result.TimedOut
}

// queryTmuxCapture pages a pane by absolute row index. It asks tmux for the
// retained history size and the pane height first, so total rows =
// history + height and tmux's coordinates (0 is the first visible row,
// negative is history) can be derived from the row index. The size query and
// the capture are separate tmux calls, so rows added in between can shift the
// indexes.
func (h *ReadQueryHandlers) queryTmuxCapture(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError) {
	capture, rpcErr := buildReadQueryCommand(p)
	if rpcErr != nil {
		return nil, rpcErr
	}
	from := 0
	if p.Cursor != "" {
		if from, rpcErr = parseTmuxCursor(p.Cursor); rpcErr != nil {
			return nil, rpcErr
		}
	}
	size, rpcErr := h.runCommand(ctx, readQueryCommand{name: "tmux", args: []string{"-N", "display-message", "-p", "-t", p.PaneID, "#{history_size} #{pane_height}"}})
	if rpcErr != nil {
		return size, rpcErr
	}
	if !succeeded(size) {
		return size, nil
	}
	history, height, rpcErr := parseTmuxPaneSize(size.Stdout)
	if rpcErr != nil {
		return nil, rpcErr
	}
	total := history + height

	if !isForwardPaging(p) {
		result, rpcErr := h.runCommand(ctx, capture)
		if rpcErr != nil {
			return result, rpcErr
		}
		if succeeded(result) && !result.StdoutTruncated {
			result.NextCursor = tmuxCursorPrefix + strconv.Itoa(total)
		}
		return result, nil
	}

	if from > total {
		return nil, invalidReadQuery(fmt.Sprintf("cursor row %d is beyond the %d rows of the pane", from, total))
	}
	if from == total {
		code := 0
		return ReadQueryResult{ExitCode: &code, NextCursor: tmuxCursorPrefix + strconv.Itoa(from)}, nil
	}
	pageSize, _ := boundedInteger(p.Lines, readQueryDefaultLines, readQueryMaxLines)
	end := min(from+pageSize, total)
	capture.args = []string{"-N", "capture-pane", "-p", "-J", "-t", p.PaneID, "-S", strconv.Itoa(from - history), "-E", strconv.Itoa(end - 1 - history)}
	result, rpcErr := h.runCommand(ctx, capture)
	if rpcErr != nil {
		return result, rpcErr
	}
	if !succeeded(result) {
		return result, nil
	}
	if result.StdoutTruncated {
		// With -J a wrapped row counts as part of one line, so the row count
		// derived from complete lines is exact only for unwrapped rows.
		complete := result.Stdout[:strings.LastIndex(result.Stdout, "\n")+1]
		result.Stdout, result.StdoutTruncated = complete, false
		result.NextCursor = tmuxCursorPrefix + strconv.Itoa(from+strings.Count(complete, "\n"))
		result.HasMore = true
		return result, nil
	}
	result.NextCursor = tmuxCursorPrefix + strconv.Itoa(end)
	result.HasMore = end < total
	return result, nil
}
