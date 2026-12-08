package agent

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	dockerCursorPrefix = "d1:"
	dockerLogsMaxAge   = 7 * 24 * time.Hour
)

// dockerCursor resumes at the first line after the last one returned. skip is
// the number of lines stamped exactly `at` that were already returned, counting
// earlier pages: `docker logs --since` includes a line whose timestamp equals
// the argument, so the continuation stream starts with the whole group at `at`.
type dockerCursor struct {
	at   time.Time
	skip int
}

func (c dockerCursor) String() string {
	return dockerCursorPrefix + c.at.UTC().Format(time.RFC3339Nano) + ":" + strconv.Itoa(c.skip)
}

func parseDockerCursor(cursor string) (dockerCursor, *proto.RPCError) {
	body, ok := strings.CutPrefix(cursor, dockerCursorPrefix)
	if !ok {
		return dockerCursor{}, invalidReadQuery("cursor is not a docker_logs cursor")
	}
	split := strings.LastIndex(body, ":")
	if split < 0 {
		return dockerCursor{}, invalidReadQuery("cursor is invalid")
	}
	at, atErr := time.Parse(time.RFC3339Nano, body[:split])
	skip, skipErr := strconv.Atoi(body[split+1:])
	if atErr != nil || skipErr != nil || skip < 0 {
		return dockerCursor{}, invalidReadQuery("cursor is invalid")
	}
	if time.Since(at) > dockerLogsMaxAge {
		return dockerCursor{}, invalidReadQuery("cursor is older than 168h")
	}
	return dockerCursor{at: at, skip: skip}, nil
}

type dockerLine struct {
	at   time.Time
	text string
}

// splitDockerStream parses "<RFC3339Nano> message" lines. A truncated stream
// loses its tail mid-line, so the partial last segment is dropped. ok is false
// when any line has no leading timestamp.
func splitDockerStream(stream string, truncated bool) (lines []dockerLine, ok bool) {
	if truncated {
		stream = stream[:strings.LastIndex(stream, "\n")+1]
	}
	if stream == "" {
		return nil, true
	}
	for _, text := range strings.SplitAfter(strings.TrimSuffix(stream, "\n"), "\n") {
		stamp, _, found := strings.Cut(text, " ")
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if !found || err != nil {
			return nil, false
		}
		lines = append(lines, dockerLine{at: at, text: strings.TrimSuffix(text, "\n")})
	}
	return lines, true
}

// cursorAfter is the cursor that resumes after all[:end].
func cursorAfter(all []dockerLine, end int) dockerCursor {
	last := all[end-1].at
	skip := 0
	for _, line := range all[:end] {
		if line.at.Equal(last) {
			skip++
		}
	}
	return dockerCursor{at: last, skip: skip}
}

// finishDockerResult adds next_cursor, and for forward paging replaces the
// separate stdout/stderr with one timestamp-ordered page (stdout before
// stderr on ties) of at most Tail lines. Output without timestamps, a failed
// or timed-out run, or a truncated newest-mode run is returned unchanged
// without a cursor.
func finishDockerResult(p ReadQueryParams, result ReadQueryResult) ReadQueryResult {
	if result.ExitCode == nil || *result.ExitCode != 0 || result.TimedOut {
		return result
	}
	forward := isForwardPaging(p)
	truncated := result.StdoutTruncated || result.StderrTruncated
	if !forward && truncated {
		return result
	}
	stdout, stdoutOK := splitDockerStream(result.Stdout, result.StdoutTruncated)
	stderr, stderrOK := splitDockerStream(result.Stderr, result.StderrTruncated)
	if !stdoutOK || !stderrOK {
		return result
	}
	all := append(append([]dockerLine{}, stdout...), stderr...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })

	if !forward {
		if len(all) > 0 {
			result.NextCursor = cursorAfter(all, len(all)).String()
		}
		return result
	}

	pageSize, _ := boundedInteger(p.Tail, readQueryDefaultLines, readQueryMaxLines)
	start := 0
	if p.Cursor != "" {
		cursor, _ := parseDockerCursor(p.Cursor)
		for start < len(all) && start < cursor.skip && all[start].at.Equal(cursor.at) {
			start++
		}
	}
	end := len(all)
	if result.StdoutTruncated {
		end = linesBefore(all, start, end, lastCompleteAt(stdout))
	}
	if result.StderrTruncated {
		end = linesBefore(all, start, end, lastCompleteAt(stderr))
	}
	hasMore := truncated
	if end-start >= pageSize {
		end, hasMore = start+pageSize, true
	}

	var page strings.Builder
	for _, line := range all[start:end] {
		page.WriteString(line.text)
		page.WriteByte('\n')
	}
	result.Stdout, result.Stderr = page.String(), ""
	result.StdoutTruncated, result.StderrTruncated = false, false
	result.HasMore = hasMore
	switch {
	case end > start:
		result.NextCursor = cursorAfter(all, end).String()
	case p.Cursor != "":
		result.NextCursor = p.Cursor
	}
	return result
}

// finishDockerStatsResult keeps the first Limit lines of a successful run and
// flags the cut as stdout_truncated. A final line without a newline (cut by the
// byte cap) counts as a line. Failed and timed-out runs are returned unchanged.
func finishDockerStatsResult(p ReadQueryParams, result ReadQueryResult) ReadQueryResult {
	if result.ExitCode == nil || *result.ExitCode != 0 || result.TimedOut {
		return result
	}
	limit, _ := boundedInteger(p.Limit, readQueryDefaultLines, readQueryMaxLines)
	end, lines := 0, 0
	for lines < limit {
		next := strings.IndexByte(result.Stdout[end:], '\n')
		if next < 0 {
			return result
		}
		end += next + 1
		lines++
	}
	if end == len(result.Stdout) {
		return result
	}
	result.Stdout = result.Stdout[:end]
	result.StdoutTruncated = true
	return result
}

// lastCompleteAt is the timestamp of the last complete line of a truncated
// stream, or the zero time when none survived. Lines at or after it may be
// missing a tie-mate cut off with the tail, so a page must stop before it.
func lastCompleteAt(lines []dockerLine) time.Time {
	if len(lines) == 0 {
		return time.Time{}
	}
	return lines[len(lines)-1].at
}

// linesBefore returns the largest end in [start, limit] such that every line
// in all[start:end] is strictly older than bound.
func linesBefore(all []dockerLine, start, limit int, bound time.Time) int {
	end := start
	for end < limit && all[end].at.Before(bound) {
		end++
	}
	return end
}
