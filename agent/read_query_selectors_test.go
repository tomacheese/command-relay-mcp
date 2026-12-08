package agent

import (
	"context"
	"encoding/json"
	"slices"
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

func TestReadQueryJournal_ChannelIsUnsupportedOnLinux(t *testing.T) {
	var ran readQueryCommand
	_, rpcErr := queryJournal(t, ReadQueryParams{Operation: readQueryJournal, Unit: "u", Channel: "System"}, journalRunner(t, ReadQueryResult{}, &ran))
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != "channel is only supported on Windows" {
		t.Errorf("error = %+v, want unsupported channel is only supported on Windows", rpcErr)
	}
	if ran.name != "" {
		t.Errorf("ran %q, want no command", ran.name)
	}
}

func TestReadQueryJournal_EmptyUnitRunsOnLinux(t *testing.T) {
	var ran readQueryCommand
	_, rpcErr := queryJournal(t, ReadQueryParams{Operation: readQueryJournal, Level: "err"}, journalRunner(t, ReadQueryResult{}, &ran))
	if rpcErr != nil {
		t.Fatalf("error = %+v, want none", rpcErr)
	}
	if ran.name != "journalctl" || slices.Contains(ran.args, "--unit") || !slices.Contains(ran.args, "--priority=err") {
		t.Errorf("ran %q %v, want journalctl with --priority=err and no --unit", ran.name, ran.args)
	}
}

func TestReadQueryJournal_AcceptsEveryPriorityName(t *testing.T) {
	for _, level := range []string{"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"} {
		cmd, rpcErr := buildReadQueryCommand(ReadQueryParams{Operation: readQueryJournal, Level: level})
		if rpcErr != nil {
			t.Errorf("level %q error = %+v, want none", level, rpcErr)
			continue
		}
		if !slices.Contains(cmd.args, "--priority="+level) {
			t.Errorf("level %q args = %v, want --priority=%s", level, cmd.args, level)
		}
	}
}

func TestReadQueryJournal_RejectsInvalidLevelAndUnitOnLinux(t *testing.T) {
	const levelMessage = "level must be one of emerg, alert, crit, err, warning, notice, info, debug"
	for _, tc := range []struct {
		name    string
		in      ReadQueryParams
		message string
	}{
		{"invalid level", ReadQueryParams{Operation: readQueryJournal, Level: "error"}, levelMessage},
		{"invalid unit", ReadQueryParams{Operation: readQueryJournal, Unit: "--help"}, "unit is invalid"},
		{"invalid unit before channel", ReadQueryParams{Operation: readQueryJournal, Unit: "--help", Channel: "System"}, "unit is invalid"},
		{"channel before level", ReadQueryParams{Operation: readQueryJournal, Channel: "System", Level: "error"}, "channel is only supported on Windows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ran readQueryCommand
			_, rpcErr := queryJournal(t, tc.in, journalRunner(t, ReadQueryResult{}, &ran))
			if rpcErr == nil || rpcErr.Message != tc.message {
				t.Fatalf("error = %+v, want message %q", rpcErr, tc.message)
			}
			if ran.name != "" {
				t.Errorf("ran %q, want no command", ran.name)
			}
		})
	}
}
