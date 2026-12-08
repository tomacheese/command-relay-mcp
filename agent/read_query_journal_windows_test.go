package agent

import (
	"strings"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func journalSince() string { return time.Now().Add(-29 * 24 * time.Hour).UTC().Format(time.RFC3339) }

func outputLines(stdout string) []string {
	var lines []string
	for _, line := range strings.Split(stdout, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestWindowsQuery_JournalOldestPagesWithCursorWithoutRepeats(t *testing.T) {
	first, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Channel: "System", Order: "oldest", Since: journalSince(), Lines: 5})
	if rpcErr != nil {
		t.Fatalf("first page error = %+v", rpcErr)
	}
	firstLines := outputLines(first.Stdout)
	if len(firstLines) < 5 || !first.HasMore || first.NextCursor == "" {
		t.Skipf("the System log has too few events in the last 29 days to page: %+v", first)
	}
	for i := 1; i < len(firstLines); i++ {
		if firstLines[i-1][:24] > firstLines[i][:24] {
			t.Fatalf("first page is not oldest first at line %d:\n%s", i, first.Stdout)
		}
	}
	second, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Channel: "System", Cursor: first.NextCursor, Lines: 5})
	if rpcErr != nil {
		t.Fatalf("second page error = %+v", rpcErr)
	}
	seen := map[string]bool{}
	for _, line := range firstLines {
		seen[line] = true
	}
	for _, line := range outputLines(second.Stdout) {
		if seen[line] {
			t.Fatalf("second page repeats a first-page line %q", line)
		}
	}
	if secondLines := outputLines(second.Stdout); len(secondLines) > 0 && secondLines[0][:24] < firstLines[len(firstLines)-1][:24] {
		t.Fatalf("second page starts before the first page ended:\n%s\n%s", first.Stdout, second.Stdout)
	}
}

func TestWindowsQuery_JournalLevelOnlyQueryWithoutUnit(t *testing.T) {
	result, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Channel: "System", Level: "err", Since: journalSince(), Lines: 20})
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	lines := outputLines(result.Stdout)
	if len(lines) == 0 {
		t.Skip("the System log has no error events in the last 29 days")
	}
	for _, line := range lines {
		if !strings.Contains(line, " Error: ") && !strings.Contains(line, " Critical: ") {
			t.Fatalf("line is not err or more severe: %q", line)
		}
	}
}

func TestWindowsQuery_JournalRejectsBadSelectors(t *testing.T) {
	cases := []struct {
		name    string
		in      ReadQueryParams
		message string
	}{
		{"unknown channel", ReadQueryParams{Operation: readQueryJournal, Channel: "Microsoft-Windows-Nope/Operational"}, "channel is not supported"},
		{"unknown level", ReadQueryParams{Operation: readQueryJournal, Level: "error"}, "level must be one of emerg, alert, crit, err, warning, notice, info, debug"},
		{"linux cursor", ReadQueryParams{Operation: readQueryJournal, Cursor: "j1:s=a;i=1"}, "cursor is not a journal_query cursor"},
		{"cursor for other channels", ReadQueryParams{Operation: readQueryJournal, Channel: "System", Cursor: encodeJournalCursor([]journalCursorEntry{{Channel: "Application", At: 1, RecordID: 1}})}, "cursor is invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := queryWindows(t, tc.in)
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.message {
				t.Fatalf("error = %+v, want invalid_request %q", rpcErr, tc.message)
			}
		})
	}
}

func TestWindowsQuery_JournalSecurityChannelIsReadOrDeniedWithReason(t *testing.T) {
	_, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Channel: "Security", Lines: 1})
	if rpcErr != nil && (rpcErr.Code != proto.ErrPermissionDenied || rpcErr.Message != "channel Security is not readable by the Agent account (access denied)") {
		t.Fatalf("error = %+v, want success or permission_denied naming the channel", rpcErr)
	}
}
