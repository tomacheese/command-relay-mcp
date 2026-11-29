//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

type fakeTmuxPane struct {
	history, height int
	captures        [][]string
	sizeCalls       int
}

func (f *fakeTmuxPane) row(i int) string { return "r" + strconv.Itoa(i) }

// run emulates the two tmux invocations: display-message returns the pane
// size, capture-pane returns the rows selected by -S/-E (coordinates are
// relative to the first visible row, -E inclusive, no -E means the last row).
func (f *fakeTmuxPane) run(t *testing.T) readQueryCommandRunner {
	return func(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
		if cmd.name != "tmux" || len(cmd.args) < 2 || cmd.args[0] != "-N" {
			t.Fatalf("unexpected command %q %q", cmd.name, cmd.args)
		}
		switch cmd.args[1] {
		case "display-message":
			f.sizeCalls++
			want := []string{"-N", "display-message", "-p", "-t", "%7", "#{history_size} #{pane_height}"}
			if !reflect.DeepEqual(cmd.args, want) {
				t.Fatalf("size query = %q, want %q", cmd.args, want)
			}
			return ReadQueryResult{Stdout: fmt.Sprintf("%d %d\n", f.history, f.height), ExitCode: exitCode(0)}, nil
		case "capture-pane":
			f.captures = append(f.captures, cmd.args)
			start, end := -f.history, f.height-1
			for i, arg := range cmd.args {
				switch arg {
				case "-S":
					start, _ = strconv.Atoi(cmd.args[i+1])
				case "-E":
					end, _ = strconv.Atoi(cmd.args[i+1])
				}
			}
			if start < -f.history {
				start = -f.history
			}
			var out strings.Builder
			for coord := start; coord <= end && coord < f.height; coord++ {
				out.WriteString(f.row(coord+f.history) + "\n")
			}
			return ReadQueryResult{Stdout: out.String(), ExitCode: exitCode(0)}, nil
		}
		t.Fatalf("unexpected tmux subcommand %q", cmd.args[1])
		return ReadQueryResult{}, nil
	}
}

func queryTmux(t *testing.T, f *fakeTmuxPane, in ReadQueryParams) (ReadQueryResult, *proto.RPCError) {
	t.Helper()
	in.Operation, in.PaneID = readQueryTmuxCapture, "%7"
	raw, _ := json.Marshal(in)
	value, rpcErr := (&ReadQueryHandlers{runCommand: f.run(t)}).Query(context.Background(), raw)
	if rpcErr != nil {
		return ReadQueryResult{}, rpcErr
	}
	return value.(ReadQueryResult), nil
}

func TestReadQueryTmux_PagingCoversEveryRowExactlyOnce(t *testing.T) {
	const history, height = 41, 10
	const total = history + height
	for _, pageSize := range []int{1, 5, 7, 20, 50, 51, 100} {
		t.Run(fmt.Sprintf("page size %d", pageSize), func(t *testing.T) {
			f := &fakeTmuxPane{history: history, height: height}
			var got []string
			in := ReadQueryParams{Lines: pageSize, Order: "oldest"}
			pages := 0
			for {
				res, rpcErr := queryTmux(t, f, in)
				if rpcErr != nil {
					t.Fatalf("Query %+v: %+v", in, rpcErr)
				}
				pages++
				if res.Stdout != "" {
					got = append(got, strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")...)
				}
				wantMore := pages*pageSize < total
				if res.HasMore != wantMore {
					t.Fatalf("page %d: has_more = %v, want %v", pages, res.HasMore, wantMore)
				}
				if !res.HasMore {
					break
				}
				in = ReadQueryParams{Lines: pageSize, Cursor: res.NextCursor}
			}
			want := make([]string, total)
			for i := range want {
				want[i] = f.row(i)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("rows = %q, want %q", got, want)
			}
		})
	}
}

func TestReadQueryTmux_PageCoordinatesAreExact(t *testing.T) {
	f := &fakeTmuxPane{history: 41, height: 10}
	in := ReadQueryParams{Lines: 20, Order: "oldest"}
	var cursors []string
	for i := 0; i < 3; i++ {
		res, rpcErr := queryTmux(t, f, in)
		if rpcErr != nil {
			t.Fatalf("Query: %+v", rpcErr)
		}
		cursors = append(cursors, res.NextCursor)
		in = ReadQueryParams{Lines: 20, Cursor: res.NextCursor}
	}
	wantCaptures := [][]string{
		{"-N", "capture-pane", "-p", "-J", "-t", "%7", "-S", "-41", "-E", "-22"},
		{"-N", "capture-pane", "-p", "-J", "-t", "%7", "-S", "-21", "-E", "-2"},
		{"-N", "capture-pane", "-p", "-J", "-t", "%7", "-S", "-1", "-E", "9"},
	}
	if !reflect.DeepEqual(f.captures, wantCaptures) {
		t.Fatalf("captures = %q, want %q", f.captures, wantCaptures)
	}
	if want := []string{"t1:20", "t1:40", "t1:51"}; !reflect.DeepEqual(cursors, want) {
		t.Fatalf("cursors = %q, want %q", cursors, want)
	}
}

func TestReadQueryTmux_CursorAtTheEndReturnsAnEmptyPageWithoutCapturing(t *testing.T) {
	f := &fakeTmuxPane{history: 41, height: 10}

	res, rpcErr := queryTmux(t, f, ReadQueryParams{Cursor: "t1:51"})

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	if res.Stdout != "" || res.NextCursor != "t1:51" || res.HasMore || res.ExitCode == nil || *res.ExitCode != 0 {
		t.Fatalf("result = %+v, want an empty successful page echoing t1:51", res)
	}
	if len(f.captures) != 0 {
		t.Fatalf("captured %q, want no capture call", f.captures)
	}
}

func TestReadQueryTmux_CursorBeyondTheEndIsRejected(t *testing.T) {
	f := &fakeTmuxPane{history: 41, height: 10}

	_, rpcErr := queryTmux(t, f, ReadQueryParams{Cursor: "t1:52"})

	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "cursor row 52 is beyond the 51 rows of the pane" {
		t.Fatalf("rpcErr = %+v, want invalid_request about row 52 of 51", rpcErr)
	}
	if len(f.captures) != 0 {
		t.Fatalf("captured %q, want no capture call", f.captures)
	}
}

func TestReadQueryTmux_NewestModeKeepsTheCaptureAndAddsACursor(t *testing.T) {
	f := &fakeTmuxPane{history: 41, height: 10}

	res, rpcErr := queryTmux(t, f, ReadQueryParams{Lines: 20})

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	want := []string{"-N", "capture-pane", "-p", "-J", "-t", "%7", "-S", "-20"}
	if len(f.captures) != 1 || !reflect.DeepEqual(f.captures[0], want) {
		t.Fatalf("captures = %q, want one capture %q", f.captures, want)
	}
	if res.NextCursor != "t1:51" || res.HasMore {
		t.Fatalf("result = %+v, want next_cursor t1:51 and no has_more", res)
	}
}

func TestReadQueryTmux_FailedSizeQueryIsReturnedUnchanged(t *testing.T) {
	failed := ReadQueryResult{Stderr: "can't find pane: %7\n", ExitCode: exitCode(1)}
	runner := func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) { return failed, nil }
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryTmuxCapture, PaneID: "%7", Order: "oldest"})

	value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	if got := value.(ReadQueryResult); !reflect.DeepEqual(got, failed) {
		t.Fatalf("result = %+v, want %+v", got, failed)
	}
}

func TestReadQueryTmux_UnparsablePaneSizeIsAnInternalError(t *testing.T) {
	for _, stdout := range []string{"", "41\n", "41 ten\n", "-1 10\n", "41 10 3\n"} {
		runner := func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) {
			return ReadQueryResult{Stdout: stdout, ExitCode: exitCode(0)}, nil
		}
		raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryTmuxCapture, PaneID: "%7", Order: "oldest"})

		_, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)

		want := fmt.Sprintf("tmux returned an unparsable pane size: %q", stdout)
		if rpcErr == nil || rpcErr.Code != proto.ErrInternal || rpcErr.Message != want {
			t.Fatalf("stdout %q: rpcErr = %+v, want internal_error %q", stdout, rpcErr, want)
		}
	}
}

func TestReadQueryTmux_RejectsInvalidCursors(t *testing.T) {
	cases := []struct {
		name    string
		cursor  string
		wantMsg string
	}{
		{"docker cursor", "d1:2026-11-30T00:00:00Z:1", "cursor is not a tmux_capture cursor"},
		{"journal cursor", "j1:s=a;i=1", "cursor is not a tmux_capture cursor"},
		{"no prefix", "5", "cursor is not a tmux_capture cursor"},
		{"empty row", "t1:", "cursor is invalid"},
		{"negative row", "t1:-1", "cursor is invalid"},
		{"non numeric row", "t1:x", "cursor is invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTmuxPane{history: 41, height: 10}
			_, rpcErr := queryTmux(t, f, ReadQueryParams{Cursor: tc.cursor})
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.wantMsg {
				t.Fatalf("rpcErr = %+v, want invalid_request %q", rpcErr, tc.wantMsg)
			}
			if f.sizeCalls != 0 {
				t.Fatalf("size query ran %d times for an invalid cursor", f.sizeCalls)
			}
		})
	}
}

func TestReadQueryTmux_TruncatedPageDropsThePartialLineAndPointsAfterTheLastCompleteOne(t *testing.T) {
	runner := func(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
		if cmd.args[1] == "display-message" {
			return ReadQueryResult{Stdout: "41 10\n", ExitCode: exitCode(0)}, nil
		}
		return ReadQueryResult{Stdout: "r0\nr1\nr2\nr3\nr", ExitCode: exitCode(0), StdoutTruncated: true}, nil
	}
	raw, _ := json.Marshal(ReadQueryParams{Operation: readQueryTmuxCapture, PaneID: "%7", Lines: 20, Cursor: "t1:10"})

	value, rpcErr := (&ReadQueryHandlers{runCommand: runner}).Query(context.Background(), raw)

	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	res := value.(ReadQueryResult)
	if res.Stdout != "r0\nr1\nr2\nr3\n" || res.StdoutTruncated || res.NextCursor != "t1:14" || !res.HasMore {
		t.Fatalf("result = %+v, want four complete rows, no truncation flag, next_cursor t1:14 and has_more", res)
	}
}
