package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// Each fixture line renders to 32 bytes, so 196 bytes keeps six complete
// stdout lines and cuts the seventh mid-line while stderr (six lines) fits.
const truncatingLimit = 196

type fixtureLine struct {
	at     time.Time
	stream string
	text   string
}

func (l fixtureLine) rendered() string {
	return l.at.UTC().Format(time.RFC3339Nano) + " " + l.text + "\n"
}

// dockerFixture builds log lines relative to a base time close to now so the
// 168h cursor bound never trips. Offsets share nanosecond values on purpose.
func dockerFixture() []fixtureLine {
	base := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	at := func(ns int) time.Time { return base.Add(time.Duration(ns)) }
	return []fixtureLine{
		{at(100), "stdout", "a1"},
		{at(100), "stderr", "e1"},
		{at(100), "stdout", "a2"},
		{at(200), "stdout", "a3"},
		{at(300), "stderr", "e2"},
		{at(300), "stdout", "a4"},
		{at(300), "stderr", "e3"},
		{at(300), "stdout", "a5"},
		{at(400), "stdout", "a6"},
		{at(500), "stderr", "e4"},
		{at(500), "stderr", "e5"},
		{at(600), "stdout", "a7"},
		{at(700), "stderr", "e6"},
	}
}

// expectedMerge is the order the Agent promises: by timestamp, stdout before
// stderr on ties, original order within a stream.
func expectedMerge(lines []fixtureLine) []string {
	stdout := []fixtureLine{}
	stderr := []fixtureLine{}
	for _, l := range lines {
		if l.stream == "stdout" {
			stdout = append(stdout, l)
		} else {
			stderr = append(stderr, l)
		}
	}
	all := append(append([]fixtureLine{}, stdout...), stderr...)
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	out := make([]string, len(all))
	for i, l := range all {
		out[i] = l.rendered()
	}
	return out
}

// fakeDocker emulates `docker logs --since T --timestamps`: every line at or
// after T on both streams, ignoring any page size, each stream capped at
// limit bytes like limitedOutput (limit 0 means unlimited).
func fakeDocker(t *testing.T, lines []fixtureLine, limit int) readQueryCommandRunner {
	t.Helper()
	return func(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
		var since time.Time
		for i, arg := range cmd.args {
			if arg == "--since" && i+1 < len(cmd.args) {
				if d, err := time.ParseDuration(cmd.args[i+1]); err == nil {
					since = time.Now().Add(-d)
					continue
				}
				parsed, err := time.Parse(time.RFC3339Nano, cmd.args[i+1])
				if err != nil {
					t.Fatalf("fake docker got --since %q: %v", cmd.args[i+1], err)
				}
				since = parsed
			}
		}
		var stdout, stderr strings.Builder
		for _, l := range lines {
			if l.at.Before(since) {
				continue
			}
			if l.stream == "stdout" {
				stdout.WriteString(l.rendered())
			} else {
				stderr.WriteString(l.rendered())
			}
		}
		res := ReadQueryResult{Stdout: stdout.String(), Stderr: stderr.String(), ExitCode: exitCode(0)}
		if limit > 0 && len(res.Stdout) > limit {
			res.Stdout, res.StdoutTruncated = res.Stdout[:limit], true
		}
		if limit > 0 && len(res.Stderr) > limit {
			res.Stderr, res.StderrTruncated = res.Stderr[:limit], true
		}
		return res, nil
	}
}

func pageDocker(t *testing.T, runner readQueryCommandRunner, pageSize int) []string {
	t.Helper()
	var got []string
	in := ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Tail: pageSize, Order: "oldest"}
	for calls := 0; ; calls++ {
		if calls > 200 {
			t.Fatalf("paging with page size %d did not terminate", pageSize)
		}
		raw, _ := json.Marshal(in)
		value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)
		if rpcErr != nil {
			t.Fatalf("Query %+v: %+v", in, rpcErr)
		}
		res := value.(ReadQueryResult)
		if res.Stderr != "" {
			t.Fatalf("forward page has separate stderr %q, want it merged into stdout", res.Stderr)
		}
		if res.Stdout != "" {
			got = append(got, strings.SplitAfter(strings.TrimSuffix(res.Stdout, "\n"), "\n")...)
		}
		if !res.HasMore {
			return got
		}
		if res.NextCursor == "" {
			t.Fatalf("has_more without next_cursor: %+v", res)
		}
		in.Cursor, in.Order = res.NextCursor, ""
	}
}

func normalize(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimSuffix(l, "\n") + "\n"
	}
	return out
}

func TestReadQueryDocker_PagingReturnsEveryLineOnceInTimestampOrder(t *testing.T) {
	lines := dockerFixture()
	want := expectedMerge(lines)
	for _, pageSize := range []int{1, 2, 3, 4, 5, 7, 11, 12, 13, 100} {
		t.Run(fmt.Sprintf("page size %d", pageSize), func(t *testing.T) {
			got := normalize(pageDocker(t, fakeDocker(t, lines, 0), pageSize))
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("paged lines =\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestReadQueryDocker_TruncatedBuffersNeverLoseOrRepeatLines(t *testing.T) {
	lines := dockerFixture()
	want := expectedMerge(lines)
	got := normalize(pageDocker(t, fakeDocker(t, lines, truncatingLimit), 50))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("paged lines =\n%q\nwant\n%q", got, want)
	}
}

func TestReadQueryDocker_TruncationDropsThePartialLineAndSetsHasMore(t *testing.T) {
	lines := dockerFixture()
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Tail: 50, Order: "oldest"})

	value, rpcErr := (&ReadQueryHandlers{runCommand: fakeDocker(t, lines, truncatingLimit)}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	res := value.(ReadQueryResult)
	if !res.HasMore || res.NextCursor == "" || res.StdoutTruncated || res.StderrTruncated {
		t.Fatalf("result = %+v, want has_more, a cursor and no truncation flags", res)
	}
	if !strings.HasSuffix(res.Stdout, "\n") {
		t.Fatalf("stdout %q ends in a partial line", res.Stdout)
	}
	for _, l := range strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n") {
		if _, rest, ok := strings.Cut(l, " "); !ok || rest == "" || strings.Contains(rest, " ") || len(rest) > 2 {
			t.Fatalf("line %q is not a complete fixture line", l)
		}
	}
}

func TestReadQueryDocker_CursorSkipDropsOnlyAlreadyReturnedLinesWithTheSameTimestamp(t *testing.T) {
	lines := dockerFixture()
	want := expectedMerge(lines)
	cursor := dockerCursor{at: lines[0].at, skip: 2}
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Tail: 100, Cursor: cursor.String()})

	value, rpcErr := (&ReadQueryHandlers{runCommand: fakeDocker(t, lines, 0)}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	got := strings.SplitAfter(strings.TrimSuffix(value.(ReadQueryResult).Stdout, "\n"), "\n")
	if !reflect.DeepEqual(normalize(got), want[2:]) {
		t.Fatalf("lines after skip=2 =\n%q\nwant\n%q", got, want[2:])
	}
}

func TestReadQueryDocker_NextCursorCountsLinesSharingTheLastTimestamp(t *testing.T) {
	lines := dockerFixture()
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Tail: 7, Order: "oldest"})

	value, rpcErr := (&ReadQueryHandlers{runCommand: fakeDocker(t, lines, 0)}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	// Merged order puts a1 a2 e1 | a3 | a4 a5 e2 e3 ...; the 7th line is e2 at offset 300ns,
	// the third of four lines at that timestamp.
	want := dockerCursor{at: lines[4].at, skip: 3}.String()
	if got := value.(ReadQueryResult).NextCursor; got != want {
		t.Fatalf("next_cursor = %q, want %q", got, want)
	}
}

func TestReadQueryDocker_NewestModeKeepsStreamsSeparateAndAddsCursor(t *testing.T) {
	lines := dockerFixture()
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Tail: 50})
	runner := fakeDocker(t, lines, 0)
	plain, _ := runner(context.Background(), readQueryCommand{args: []string{"--since", lines[0].at.Format(time.RFC3339Nano)}})

	value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	res := value.(ReadQueryResult)
	if res.Stdout != plain.Stdout || res.Stderr != plain.Stderr || res.HasMore {
		t.Fatalf("newest mode changed the output or set has_more: %+v", res)
	}
	want := dockerCursor{at: lines[len(lines)-1].at, skip: 1}.String()
	if res.NextCursor != want {
		t.Fatalf("next_cursor = %q, want %q", res.NextCursor, want)
	}
}

func TestReadQueryDocker_NewestModeWithoutUsableTimestampsHasNoCursor(t *testing.T) {
	cases := []struct {
		name   string
		result ReadQueryResult
	}{
		{"nonzero exit", ReadQueryResult{Stderr: "Error response from daemon: No such container: api\n", ExitCode: exitCode(1)}},
		{"line without timestamp", ReadQueryResult{Stdout: "plain line\n", ExitCode: exitCode(0)}},
		{"truncated", ReadQueryResult{Stdout: "2026-11-30T00:00:00Z a\n", ExitCode: exitCode(0), StdoutTruncated: true}},
		{"timed out", ReadQueryResult{Stdout: "2026-11-30T00:00:00Z a\n", TimedOut: true}},
		{"empty", ReadQueryResult{ExitCode: exitCode(0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) { return tc.result, nil }
			raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api"})
			value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)
			if rpcErr != nil {
				t.Fatalf("Query: %+v", rpcErr)
			}
			if got := value.(ReadQueryResult); !reflect.DeepEqual(got, tc.result) {
				t.Fatalf("result = %+v, want it returned unchanged: %+v", got, tc.result)
			}
		})
	}
}

func TestReadQueryDocker_ForwardPageWithoutTimestampsIsReturnedRaw(t *testing.T) {
	want := ReadQueryResult{Stdout: "plain line\n", ExitCode: exitCode(0)}
	runner := func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) { return want, nil }
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Order: "oldest"})

	value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	if got := value.(ReadQueryResult); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
}

func TestReadQueryDocker_EmptyContinuationEchoesTheCursor(t *testing.T) {
	lines := dockerFixture()
	cursor := dockerCursor{at: lines[len(lines)-1].at, skip: 1}.String()
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Cursor: cursor})

	value, rpcErr := (&ReadQueryHandlers{runCommand: fakeDocker(t, lines, 0)}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	res := value.(ReadQueryResult)
	if res.Stdout != "" || res.NextCursor != cursor || res.HasMore {
		t.Fatalf("result = %+v, want an empty page that echoes %q", res, cursor)
	}
}

func TestBuildReadQueryCommand_DockerLogsPaging(t *testing.T) {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second).Add(123456789)
	cursor := dockerCursor{at: at, skip: 2}.String()
	cases := []struct {
		name string
		in   ReadQueryParams
		want []string
	}{
		{"oldest reads forward from the since bound", ReadQueryParams{Operation: readQueryDockerLogs, Container: "api_1", Tail: 24, Since: "90m", Order: "oldest"}, []string{"logs", "--since", "1h30m0s", "--timestamps", "api_1"}},
		{"cursor continues from the cursor timestamp and ignores since", ReadQueryParams{Operation: readQueryDockerLogs, Container: "api_1", Since: "not a duration", Cursor: cursor}, []string{"logs", "--since", at.Format(time.RFC3339Nano), "--timestamps", "api_1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, rpcErr := buildReadQueryCommand(tc.in)
			if rpcErr != nil {
				t.Fatalf("buildReadQueryCommand: %+v", rpcErr)
			}
			if got.name != "docker" || !reflect.DeepEqual(got.args, tc.want) {
				t.Fatalf("query = (%q, %q), want (docker, %q)", got.name, got.args, tc.want)
			}
		})
	}
}

func TestBuildReadQueryCommand_DockerLogsRejectsInvalidCursors(t *testing.T) {
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	old := time.Now().Add(-169 * time.Hour).UTC().Format(time.RFC3339Nano)
	cases := []struct {
		name    string
		cursor  string
		wantMsg string
	}{
		{"journal cursor", "j1:s=a;i=1", "cursor is not a docker_logs cursor"},
		{"tmux cursor", "t1:4", "cursor is not a docker_logs cursor"},
		{"no prefix", recent + ":1", "cursor is not a docker_logs cursor"},
		{"no skip", "d1:" + recent, "cursor is invalid"},
		{"bad timestamp", "d1:yesterday:1", "cursor is invalid"},
		{"negative skip", "d1:" + recent + ":-1", "cursor is invalid"},
		{"non numeric skip", "d1:" + recent + ":x", "cursor is invalid"},
		{"older than 168h", "d1:" + old + ":0", "cursor is older than 168h"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := buildReadQueryCommand(ReadQueryParams{Operation: readQueryDockerLogs, Container: "api", Cursor: tc.cursor})
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.wantMsg {
				t.Fatalf("rpcErr = %+v, want invalid_request %q", rpcErr, tc.wantMsg)
			}
		})
	}
}

func TestReadQueryDockerComposeLS_ExplainsAMissingPlugin(t *testing.T) {
	const flagError = "unknown flag: --format\n\nUsage:  docker [OPTIONS] COMMAND\n"
	lsArgs := []string{"compose", "ls", "--format", "json"}
	versionArgs := []string{"compose", "version"}
	cases := []struct {
		name       string
		ls         ReadQueryResult
		probe      ReadQueryResult
		probeErr   *proto.RPCError
		wantProbe  bool
		wantStderr string
	}{
		{name: "success is not probed", ls: ReadQueryResult{Stdout: "[]\n", ExitCode: exitCode(0)}, wantStderr: ""},
		{name: "timeout is not probed", ls: ReadQueryResult{Stderr: flagError, TimedOut: true}, wantStderr: flagError},
		{name: "failure with a working plugin is unchanged", ls: ReadQueryResult{Stderr: "daemon down\n", ExitCode: exitCode(1)}, probe: ReadQueryResult{ExitCode: exitCode(0)}, wantProbe: true, wantStderr: "daemon down\n"},
		{name: "failure without the plugin gets the message", ls: ReadQueryResult{Stderr: flagError, ExitCode: exitCode(125)}, probe: ReadQueryResult{Stderr: flagError, ExitCode: exitCode(125)}, wantProbe: true, wantStderr: composePluginMissingMessage + "\n" + flagError},
		{name: "probe rpc error leaves the result unchanged", ls: ReadQueryResult{Stderr: flagError, ExitCode: exitCode(125)}, probeErr: &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}, wantProbe: true, wantStderr: flagError},
		{name: "probe timeout leaves the result unchanged", ls: ReadQueryResult{Stderr: flagError, ExitCode: exitCode(125)}, probe: ReadQueryResult{TimedOut: true}, wantProbe: true, wantStderr: flagError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []readQueryCommand
			h := &ReadQueryHandlers{runCommand: func(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
				calls = append(calls, cmd)
				if reflect.DeepEqual(cmd.args, versionArgs) {
					return tc.probe, tc.probeErr
				}
				return tc.ls, nil
			}}
			raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryDockerComposeLS})
			value, rpcErr := h.Query(context.Background(), raw)
			if rpcErr != nil {
				t.Fatalf("Query: %+v", rpcErr)
			}
			got := value.(ReadQueryResult)
			want := tc.ls
			want.Stderr = tc.wantStderr
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("result = %+v, want %+v", got, want)
			}
			wantCalls := []readQueryCommand{{name: "docker", args: lsArgs}}
			if tc.wantProbe {
				wantCalls = append(wantCalls, readQueryCommand{name: "docker", args: versionArgs})
			}
			if !reflect.DeepEqual(calls, wantCalls) {
				t.Fatalf("calls = %+v, want %+v", calls, wantCalls)
			}
		})
	}
}
