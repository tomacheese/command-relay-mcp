package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

func queryWindows(t *testing.T, params ReadQueryParams) (ReadQueryResult, *proto.RPCError) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	result, rpcErr := NewReadQueryHandlers().Query(context.Background(), raw)
	if rpcErr != nil {
		return ReadQueryResult{}, rpcErr
	}
	return result.(ReadQueryResult), nil
}

func TestWindowsQuery_TmuxIsUnsupported(t *testing.T) {
	for _, operation := range []string{readQueryTmuxSessions, readQueryTmuxPanes, readQueryTmuxCapture} {
		_, rpcErr := queryWindows(t, ReadQueryParams{Operation: operation, Session: "main", PaneID: "%1"})
		if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "tmux is not available on Windows" {
			t.Fatalf("%s: error = %+v, want unsupported", operation, rpcErr)
		}
	}
}

func TestWindowsQuery_SystemdTimersAreUnsupported(t *testing.T) {
	_, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQuerySystemdTimers, Scope: "system"})
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "systemd timers are not available on Windows" {
		t.Fatalf("error = %+v, want unsupported", rpcErr)
	}
}

func TestWindowsQuery_ServiceStatusOfRunningService(t *testing.T) {
	result, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQuerySystemdStatus, Unit: "EventLog"})
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	for _, want := range []string{"Id=EventLog\n", "LoadState=loaded\n", "ActiveState=active\n", "SubState=running\n"} {
		if !strings.Contains(result.Stdout, want) {
			t.Fatalf("stdout = %q, missing %q", result.Stdout, want)
		}
	}
}

func TestWindowsQuery_ServiceStatusOfMissingService(t *testing.T) {
	result, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQuerySystemdStatus, Unit: "no-such-service-for-relay-test"})
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	if !strings.Contains(result.Stdout, "LoadState=not-found\n") || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestWindowsQuery_ServiceUnitsListsRunningServices(t *testing.T) {
	result, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQuerySystemdUnits})
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	if !strings.Contains(result.Stdout, "EventLog loaded active running ") {
		t.Fatalf("stdout does not list the EventLog service as running:\n%.500s", result.Stdout)
	}
}

func TestWindowsQuery_JournalQueryReadsEventLog(t *testing.T) {
	result, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Unit: "EventLog", Lines: 5})
	if rpcErr != nil {
		t.Fatalf("error = %+v", rpcErr)
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestWindowsQuery_InvalidUnitIsRejected(t *testing.T) {
	_, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQueryJournal, Unit: "x' or '1'='1"})
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "unit is invalid" {
		t.Fatalf("error = %+v, want invalid unit", rpcErr)
	}
}

func TestWindowsQuery_TmuxPagingArgumentsAreUnsupported(t *testing.T) {
	cases := []struct {
		name    string
		in      ReadQueryParams
		wantMsg string
	}{
		{"tmux cursor", ReadQueryParams{Operation: readQueryTmuxCapture, PaneID: "%1", Cursor: "t1:0"}, "tmux is not available on Windows"},
		{"tmux order oldest", ReadQueryParams{Operation: readQueryTmuxCapture, PaneID: "%1", Order: "oldest"}, "tmux is not available on Windows"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, rpcErr := queryWindows(t, tc.in)
			if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != tc.wantMsg {
				t.Fatalf("error = %+v, want unsupported %q", rpcErr, tc.wantMsg)
			}
		})
	}
}

func TestWindowsQuery_SCMAccessMasks(t *testing.T) {
	if scmAccessQuery != windows.SC_MANAGER_CONNECT {
		t.Fatalf("scmAccessQuery = %#x, want CONNECT only", scmAccessQuery)
	}
	if scmAccessEnumerate != windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE {
		t.Fatalf("scmAccessEnumerate = %#x, want CONNECT|ENUMERATE_SERVICE", scmAccessEnumerate)
	}
}

func TestWindowsQuery_ServiceEnumerationReasonMatchesSCM(t *testing.T) {
	reason := ServiceEnumerationUnavailableReason()
	_, rpcErr := queryWindows(t, ReadQueryParams{Operation: readQuerySystemdUnits})
	switch {
	case reason == "" && rpcErr != nil:
		t.Fatalf("no reason reported but systemd_units failed: %+v", rpcErr)
	case reason != "" && (rpcErr == nil || rpcErr.Code != proto.ErrPermissionDenied || rpcErr.Message != reason):
		t.Fatalf("reason %q but systemd_units error = %+v", reason, rpcErr)
	}
}
