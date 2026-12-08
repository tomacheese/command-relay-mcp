package agent

import (
	"context"
	"encoding/json"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestReadQuery_LevelAndChannelAreRejectedOutsideJournalQuery(t *testing.T) {
	for _, in := range []ReadQueryParams{
		{Operation: readQueryDockerPS, Level: "err"},
		{Operation: readQuerySystemdStatus, Unit: "u", Channel: "System"},
	} {
		raw, _ := json.Marshal(in)
		_, rpcErr := (&ReadQueryHandlers{}).Query(context.Background(), raw)
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "level and channel are only supported by journal_query" {
			t.Errorf("Query(%+v) error = %+v, want invalid_request about journal_query", in, rpcErr)
		}
	}
}

func TestReadQuery_ScopeIsValidatedBeforeRunningAnything(t *testing.T) {
	const badValue = `scope must be "user" or "system"`
	const badOperation = "scope is only supported by systemd_status, systemd_units, systemd_timers, and journal_query"
	cases := []struct {
		in   ReadQueryParams
		want string
	}{
		{ReadQueryParams{Operation: readQuerySystemdUnits, Scope: "root"}, badValue},
		{ReadQueryParams{Operation: readQueryDockerPS, Scope: "root"}, badValue},
		{ReadQueryParams{Operation: readQueryDockerPS, Scope: "system"}, badOperation},
		{ReadQueryParams{Operation: readQueryGitStatus, Scope: "user"}, badOperation},
	}
	for _, tc := range cases {
		raw, _ := json.Marshal(tc.in)
		called := false
		h := &ReadQueryHandlers{runCommand: func(context.Context, readQueryCommand) (ReadQueryResult, *proto.RPCError) {
			called = true
			return ReadQueryResult{}, nil
		}}
		_, rpcErr := h.Query(context.Background(), raw)
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tc.want {
			t.Errorf("Query(%+v) error = %+v, want invalid_request %q", tc.in, rpcErr, tc.want)
		}
		if called {
			t.Errorf("Query(%+v) reached the command runner", tc.in)
		}
	}
}

func TestReadQueryParams_OmitsEmptyScope(t *testing.T) {
	raw, err := json.Marshal(ReadQueryParams{Operation: readQuerySystemdUnits})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"operation":"systemd_units"}`; string(raw) != want {
		t.Errorf("marshal = %s, want %s", raw, want)
	}
}

func TestReadQueryJournal_LevelAndChannelAreUnsupportedOnLinux(t *testing.T) {
	for _, in := range []ReadQueryParams{
		{Operation: readQueryJournal, Unit: "u", Level: "err"},
		{Operation: readQueryJournal, Unit: "u", Channel: "System"},
	} {
		var ran readQueryCommand
		_, rpcErr := queryJournal(t, in, journalRunner(t, ReadQueryResult{}, &ran))
		if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "level and channel are only supported on Windows" {
			t.Errorf("Query(%+v) error = %+v, want unsupported on Linux", in, rpcErr)
		}
		if ran.name != "" {
			t.Errorf("Query(%+v) ran %q, want no command", in, ran.name)
		}
	}
}

func TestReadQueryJournal_EmptyUnitStillFailsFirstOnLinux(t *testing.T) {
	var ran readQueryCommand
	_, rpcErr := queryJournal(t, ReadQueryParams{Operation: readQueryJournal, Level: "err"}, journalRunner(t, ReadQueryResult{}, &ran))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "unit is invalid" {
		t.Fatalf("error = %+v, want invalid_request unit is invalid", rpcErr)
	}
}
