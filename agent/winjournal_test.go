package agent

import (
	"encoding/base64"
	"fmt"
	"math"
	"strings"
	"syscall"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func jt(sec int) time.Time { return time.Date(2026, 12, 1, 10, 0, sec, 0, time.UTC) }

func ev(channel string, sec int, id uint64) eventLine {
	return eventLine{At: jt(sec), Channel: channel, RecordID: id, Text: fmt.Sprintf("%s-%d-%d\n", channel, sec, id)}
}

func TestJournalChannelSelection(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", []string{"System", "Application"}},
		{"system", []string{"System"}},
		{"SECURITY", []string{"Security"}},
		{"microsoft-windows-powershell/operational", []string{"Microsoft-Windows-PowerShell/Operational"}},
	}
	for _, tc := range cases {
		got, rpcErr := journalChannelSelection(tc.in)
		if rpcErr != nil || strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("journalChannelSelection(%q) = %v, %+v, want %v", tc.in, got, rpcErr, tc.want)
		}
	}
	_, rpcErr := journalChannelSelection("Microsoft-Windows-Kernel-Power/Thermal-Operational")
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "channel is not supported" {
		t.Fatalf("unlisted channel error = %+v, want invalid_request channel is not supported", rpcErr)
	}
}

func TestJournalLevelClause(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"emerg":   "Level>=1 and Level<=1",
		"alert":   "Level>=1 and Level<=1",
		"crit":    "Level>=1 and Level<=1",
		"err":     "Level>=1 and Level<=2",
		"warning": "Level>=1 and Level<=3",
		"notice":  "Level<=4",
		"info":    "Level<=4",
		"debug":   "",
	}
	for level, want := range cases {
		got, rpcErr := journalLevelClause(level)
		if rpcErr != nil || got != want {
			t.Errorf("journalLevelClause(%q) = %q, %+v, want %q", level, got, rpcErr, want)
		}
	}
	for _, bad := range []string{"error", "ERR", "Warning", "5"} {
		_, rpcErr := journalLevelClause(bad)
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "level must be one of emerg, alert, crit, err, warning, notice, info, debug" {
			t.Errorf("journalLevelClause(%q) error = %+v, want invalid_request", bad, rpcErr)
		}
	}
}

func TestJournalCursor_RoundTrip(t *testing.T) {
	channels := []string{"System", "Application"}
	entries := []journalCursorEntry{{Channel: "System", At: jt(5).UnixNano(), RecordID: 7}, {Channel: "Application", At: jt(3).UnixNano(), RecordID: 0}}
	cursor := encodeJournalCursor(entries)
	if !strings.HasPrefix(cursor, "jw1:") {
		t.Fatalf("cursor = %q, want jw1: prefix", cursor)
	}
	got, rpcErr := decodeJournalCursor(cursor, channels)
	if rpcErr != nil || len(got) != 2 || got[0] != entries[0] || got[1] != entries[1] {
		t.Fatalf("decode = %+v, %+v, want %+v", got, rpcErr, entries)
	}
}

func TestJournalCursor_ReordersEntriesToTheQueriedChannels(t *testing.T) {
	cursor := encodeJournalCursor([]journalCursorEntry{{Channel: "Application", At: 2, RecordID: 1}, {Channel: "System", At: 3, RecordID: 2}})
	got, rpcErr := decodeJournalCursor(cursor, []string{"System", "Application"})
	if rpcErr != nil || got[0].Channel != "System" || got[1].Channel != "Application" {
		t.Fatalf("decode = %+v, %+v, want entries in System, Application order", got, rpcErr)
	}
}

func rawCursor(body string) string {
	return "jw1:" + base64.RawURLEncoding.EncodeToString([]byte(body))
}

func TestJournalCursor_RejectsInvalidCursors(t *testing.T) {
	channels := []string{"System", "Application"}
	valid := `[{"c":"System","t":5,"r":1},{"c":"Application","t":5,"r":1}]`
	cases := []struct {
		name    string
		cursor  string
		message string
	}{
		{"linux cursor", "j1:s=a;i=1", "cursor is not a journal_query cursor"},
		{"no prefix", "abc", "cursor is not a journal_query cursor"},
		{"bad base64", "jw1:!!!", "cursor is invalid"},
		{"not json", rawCursor("nope"), "cursor is invalid"},
		{"object not array", rawCursor(`{"c":"System"}`), "cursor is invalid"},
		{"unknown field", rawCursor(`[{"c":"System","t":5,"r":1,"x":1},{"c":"Application","t":5,"r":1}]`), "cursor is invalid"},
		{"trailing data", rawCursor(valid + " []"), "cursor is invalid"},
		{"missing channel", rawCursor(`[{"c":"System","t":5,"r":1}]`), "cursor is invalid"},
		{"extra channel", rawCursor(`[{"c":"System","t":5,"r":1},{"c":"Application","t":5,"r":1},{"c":"Security","t":5,"r":1}]`), "cursor is invalid"},
		{"duplicate channel", rawCursor(`[{"c":"System","t":5,"r":1},{"c":"System","t":5,"r":1}]`), "cursor is invalid"},
		{"unknown channel", rawCursor(`[{"c":"System","t":5,"r":1},{"c":"Nope","t":5,"r":1}]`), "cursor is invalid"},
		{"zero time", rawCursor(`[{"c":"System","t":0,"r":1},{"c":"Application","t":5,"r":1}]`), "cursor is invalid"},
		{"negative record", rawCursor(`[{"c":"System","t":5,"r":-1},{"c":"Application","t":5,"r":1}]`), "cursor is invalid"},
		{"too long", "jw1:" + strings.Repeat("A", 1021), "cursor is invalid"},
	}
	for _, tc := range cases {
		_, rpcErr := decodeJournalCursor(tc.cursor, channels)
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.message {
			t.Errorf("%s: error = %+v, want invalid_request %q", tc.name, rpcErr, tc.message)
		}
	}
	if _, rpcErr := decodeJournalCursor(rawCursor(valid), channels); rpcErr != nil {
		t.Fatalf("the valid control cursor was rejected: %+v", rpcErr)
	}
}

func TestIsAfterCursor(t *testing.T) {
	c := journalCursorEntry{Channel: "System", At: jt(5).UnixNano(), RecordID: 10}
	cases := []struct {
		name string
		e    eventLine
		want bool
	}{
		{"later time lower id", ev("System", 6, 1), true},
		{"same time larger id", ev("System", 5, 11), true},
		{"same time same id", ev("System", 5, 10), false},
		{"same time smaller id", ev("System", 5, 9), false},
		{"earlier time larger id", ev("System", 4, 99), false},
	}
	for _, tc := range cases {
		if got := isAfterCursor(tc.e, c); got != tc.want {
			t.Errorf("%s: isAfterCursor = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMergeForward_AscendingByTimeChannelThenRecord(t *testing.T) {
	system := []eventLine{ev("System", 1, 1), ev("System", 3, 2), ev("System", 3, 3)}
	app := []eventLine{ev("Application", 2, 1), ev("Application", 3, 9)}
	got := joinEvents(mergeForward(4, system, app))
	want := "System-1-1\nApplication-2-1\nApplication-3-9\nSystem-3-2\n"
	if got != want {
		t.Fatalf("merged = %q, want %q", got, want)
	}
}

func fakeChannelReader(all map[string][]eventLine) func(channel string, c journalCursorEntry, limit int) []eventLine {
	return func(channel string, c journalCursorEntry, limit int) []eventLine {
		var out []eventLine
		for _, e := range all[channel] {
			if isAfterCursor(e, c) && len(out) < limit {
				out = append(out, e)
			}
		}
		return out
	}
}

// pageThrough pages forward over a fake log using only the cursors the page
// shaper returns, as the Agent does across calls.
func pageThrough(t *testing.T, all map[string][]eventLine, lines int) []string {
	t.Helper()
	channels := []string{"System", "Application"}
	read := fakeChannelReader(all)
	incoming := journalStartEntries(channels, jt(0))
	var seen []string
	for page := 0; page < 20; page++ {
		chunks := make([][]eventLine, len(channels))
		for i, ch := range channels {
			chunks[i] = read(ch, incoming[i], lines)
		}
		result := shapeJournalPage(journalPageInput{Forward: true, Lines: lines, Channels: channels, Incoming: incoming, Read: chunks, Page: mergeForward(lines, chunks...)})
		for _, line := range strings.Split(strings.TrimSuffix(result.Stdout, "\n"), "\n") {
			if line != "" {
				seen = append(seen, line)
			}
		}
		if !result.HasMore {
			return seen
		}
		var rpcErr *proto.RPCError
		incoming, rpcErr = decodeJournalCursor(result.NextCursor, channels)
		if rpcErr != nil {
			t.Fatalf("returned cursor was rejected: %+v", rpcErr)
		}
	}
	t.Fatal("paging did not finish")
	return nil
}

func TestShapeJournalPage_ForwardPagingHasNoDuplicatesOrGaps(t *testing.T) {
	all := map[string][]eventLine{
		"System":      {ev("System", 1, 1), ev("System", 3, 2), ev("System", 3, 3), ev("System", 8, 4), ev("System", 9, 5)},
		"Application": {ev("Application", 2, 1), ev("Application", 3, 2), ev("Application", 3, 3), ev("Application", 7, 4)},
	}
	want := "System-1-1,Application-2-1,Application-3-2,Application-3-3,System-3-2,System-3-3,Application-7-4,System-8-4,System-9-5"
	for _, lines := range []int{1, 2, 3, 4, 100} {
		if got := strings.Join(pageThrough(t, all, lines), ","); got != want {
			t.Errorf("lines=%d: paged = %s, want %s", lines, got, want)
		}
	}
}

func TestShapeJournalPage_ResumesAfterRecordIDsRestart(t *testing.T) {
	channels := []string{"System"}
	incoming := []journalCursorEntry{{Channel: "System", At: jt(5).UnixNano(), RecordID: 500}}
	cleared := []eventLine{ev("System", 6, 1), ev("System", 7, 2)}
	read := fakeChannelReader(map[string][]eventLine{"System": cleared})("System", incoming[0], 10)
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 10, Channels: channels, Incoming: incoming, Read: [][]eventLine{read}, Page: mergeForward(10, read)})
	if result.Stdout != "System-6-1\nSystem-7-2\n" || result.HasMore {
		t.Fatalf("result = %+v, want both events after the log was cleared and no has_more", result)
	}
}

func TestShapeJournalPage_FilledPageHasMoreAndPerChannelCursor(t *testing.T) {
	channels := []string{"System", "Application"}
	incoming := journalStartEntries(channels, jt(0))
	system := []eventLine{ev("System", 1, 1), ev("System", 4, 2)}
	app := []eventLine{ev("Application", 2, 1), ev("Application", 5, 2)}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 2, Channels: channels, Incoming: incoming, Read: [][]eventLine{system, app}, Page: mergeForward(2, system, app)})
	if result.Stdout != "System-1-1\nApplication-2-1\n" || !result.HasMore {
		t.Fatalf("result = %+v, want the two oldest events and has_more", result)
	}
	got, rpcErr := decodeJournalCursor(result.NextCursor, channels)
	want := []journalCursorEntry{{Channel: "System", At: jt(2).UnixNano(), RecordID: 0}, {Channel: "Application", At: jt(2).UnixNano(), RecordID: 1}}
	if rpcErr != nil || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("cursor = %+v, %+v, want %+v", got, rpcErr, want)
	}
}

func TestShapeJournalPage_ChannelWithoutIncludedEventsIsRaisedToThePageEnd(t *testing.T) {
	channels := []string{"System", "Application"}
	incoming := []journalCursorEntry{{Channel: "System", At: jt(1).UnixNano(), RecordID: 1}, {Channel: "Application", At: jt(2).UnixNano(), RecordID: 4}}
	system := []eventLine{ev("System", 3, 2)}
	app := []eventLine{ev("Application", 9, 5)}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 1, Channels: channels, Incoming: incoming, Read: [][]eventLine{system, app}, Page: mergeForward(1, system, app)})
	got, _ := decodeJournalCursor(result.NextCursor, channels)
	if got[0].RecordID != 2 || got[1] != (journalCursorEntry{Channel: "Application", At: jt(3).UnixNano(), RecordID: math.MaxUint64}) {
		t.Fatalf("cursor = %+v, want System at record 2 and Application raised to the end of the page", got)
	}
}

func TestShapeJournalPage_ShortPageClearsHasMore(t *testing.T) {
	channels := []string{"System"}
	events := []eventLine{ev("System", 1, 1)}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 5, Channels: channels, Incoming: journalStartEntries(channels, jt(0)), Read: [][]eventLine{events}, Page: events})
	if result.HasMore || result.NextCursor == "" || *result.ExitCode != 0 {
		t.Fatalf("result = %+v, want no has_more, a cursor and exit code 0", result)
	}
}

func TestShapeJournalPage_EmptyContinuationEchoesTheCursor(t *testing.T) {
	channels := []string{"System", "Application"}
	incoming := []journalCursorEntry{{Channel: "System", At: jt(4).UnixNano(), RecordID: 3}, {Channel: "Application", At: jt(2).UnixNano(), RecordID: 1}}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 5, Channels: channels, Incoming: incoming, Read: [][]eventLine{nil, nil}})
	if result.Stdout != "" || result.HasMore || result.NextCursor != encodeJournalCursor(incoming) {
		t.Fatalf("result = %+v, want empty stdout and the incoming cursor", result)
	}
}

func TestShapeJournalPage_NewestModeCursorFollowsNewestEventRead(t *testing.T) {
	channels := []string{"System", "Application"}
	incoming := journalStartEntries(channels, jt(0))
	system := []eventLine{ev("System", 9, 7), ev("System", 8, 6)}
	merged := mergeEvents(1, system, nil)
	result := shapeJournalPage(journalPageInput{Forward: false, Lines: 1, Channels: channels, Incoming: incoming, Read: [][]eventLine{system, nil}, Page: merged})
	got, rpcErr := decodeJournalCursor(result.NextCursor, channels)
	if rpcErr != nil || result.HasMore || got[0] != (journalCursorEntry{Channel: "System", At: jt(9).UnixNano(), RecordID: 7}) || got[1] != incoming[1] {
		t.Fatalf("result = %+v, cursor = %+v, %+v; want System at its newest event, Application at since, no has_more", result, got, rpcErr)
	}
}

func TestShapeJournalPage_TruncatedPageHasNoCursor(t *testing.T) {
	channels := []string{"System"}
	big := eventLine{At: jt(1), Channel: "System", RecordID: 1, Text: strings.Repeat("x", proto.MaxCommandOutputBytes+10) + "\n"}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 1, Channels: channels, Incoming: journalStartEntries(channels, jt(0)), Read: [][]eventLine{{big}}, Page: []eventLine{big}})
	if !result.StdoutTruncated || len(result.Stdout) != proto.MaxCommandOutputBytes || result.NextCursor != "" || !result.HasMore {
		t.Fatalf("truncated = %v, len = %d, cursor = %q, has_more = %v; want truncated at the limit, no cursor, has_more", result.StdoutTruncated, len(result.Stdout), result.NextCursor, result.HasMore)
	}
}

func TestMapEventLogError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		code    string
		message string
	}{
		{"access denied", fmt.Errorf("EvtQuery Security: %w", syscall.Errno(5)), proto.ErrPermissionDenied, "channel Security is not readable by the Agent account (access denied)"},
		{"channel missing", fmt.Errorf("EvtQuery Security: %w", syscall.Errno(15007)), proto.ErrInvalidRequest, "channel Security does not exist on this machine"},
		{"other errno", fmt.Errorf("EvtNext Security: %w", syscall.Errno(1)), proto.ErrInternal, "event log could not be queried for channel Security"},
		{"no errno", fmt.Errorf("render failed"), proto.ErrInternal, "event log could not be queried for channel Security"},
	}
	for _, tc := range cases {
		got := mapEventLogError("Security", tc.err)
		if got.Code != tc.code || got.Message != tc.message {
			t.Errorf("%s: got %+v, want %s %q", tc.name, got, tc.code, tc.message)
		}
	}
}

func eventOrderKey(e eventLine) string {
	return fmt.Sprintf("%020d/%s/%020d", e.At.UnixNano(), e.Channel, e.RecordID)
}

// A channel whose record order differs from its time order must not make a
// later page start before the end of the previous one.
func TestShapeJournalPage_ForwardPagesNeverGoBackwardsAcrossChannels(t *testing.T) {
	channels := []string{"System", "Application"}
	all := map[string][]eventLine{
		"System":      {ev("System", 1, 1), ev("System", 9, 2), ev("System", 3, 3)},
		"Application": {ev("Application", 5, 1), ev("Application", 6, 2)},
	}
	read := fakeChannelReader(all)
	incoming := journalStartEntries(channels, jt(0))
	var last string
	for page := 0; page < 20; page++ {
		chunks := make([][]eventLine, len(channels))
		for i, ch := range channels {
			chunks[i] = read(ch, incoming[i], 2)
		}
		merged := mergeForward(2, chunks...)
		for _, e := range merged {
			if key := eventOrderKey(e); key < last {
				t.Fatalf("page %d returned %s after %s", page, key, last)
			}
			last = eventOrderKey(e)
		}
		result := shapeJournalPage(journalPageInput{Forward: true, Lines: 2, Channels: channels, Incoming: incoming, Read: chunks, Page: merged})
		if !result.HasMore {
			return
		}
		var rpcErr *proto.RPCError
		if incoming, rpcErr = decodeJournalCursor(result.NextCursor, channels); rpcErr != nil {
			t.Fatalf("returned cursor was rejected: %+v", rpcErr)
		}
	}
	t.Fatal("paging did not finish")
}

func TestShapeJournalPage_CursorIsFlooredAtTheLastEventOfThePage(t *testing.T) {
	channels := []string{"A", "B", "C"}
	last := ev("B", 5, 7)
	page := []eventLine{ev("A", 4, 1), last}
	incoming := []journalCursorEntry{
		{Channel: "A", At: jt(4).UnixNano(), RecordID: 1},
		{Channel: "B", At: jt(2).UnixNano(), RecordID: 1},
		{Channel: "C", At: jt(9).UnixNano(), RecordID: 3},
	}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 2, Channels: channels, Incoming: incoming, Read: [][]eventLine{page[:1], page[1:], nil}, Page: page})
	got, rpcErr := decodeJournalCursor(result.NextCursor, channels)
	want := []journalCursorEntry{
		{Channel: "A", At: jt(5).UnixNano(), RecordID: math.MaxUint64},
		{Channel: "B", At: jt(5).UnixNano(), RecordID: 7},
		{Channel: "C", At: jt(9).UnixNano(), RecordID: 3},
	}
	if rpcErr != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("cursor = %+v, %+v, want %+v", got, rpcErr, want)
	}
}

func TestShapeJournalPage_FloorAfterLastChannelAllowsLaterRecordsAtTheSameInstant(t *testing.T) {
	channels := []string{"A", "B"}
	page := []eventLine{ev("A", 5, 7)}
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 1, Channels: channels, Incoming: journalStartEntries(channels, jt(0)), Read: [][]eventLine{page, nil}, Page: page})
	got, rpcErr := decodeJournalCursor(result.NextCursor, channels)
	want := journalCursorEntry{Channel: "B", At: jt(5).UnixNano(), RecordID: 0}
	if rpcErr != nil || got[1] != want {
		t.Fatalf("cursor = %+v, %+v, want channel B at %+v", got, rpcErr, want)
	}
}

func TestShapeJournalPage_ShortPageKeepsTheChannelEntries(t *testing.T) {
	channels := []string{"System", "Application"}
	page := []eventLine{ev("System", 5, 7)}
	incoming := journalStartEntries(channels, jt(0))
	result := shapeJournalPage(journalPageInput{Forward: true, Lines: 3, Channels: channels, Incoming: incoming, Read: [][]eventLine{page, nil}, Page: page})
	got, rpcErr := decodeJournalCursor(result.NextCursor, channels)
	if rpcErr != nil || got[1] != incoming[1] {
		t.Fatalf("cursor = %+v, %+v, want Application unchanged on a page that is not full", got, rpcErr)
	}
}
