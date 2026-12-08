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
