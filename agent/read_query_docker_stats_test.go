package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestBuildReadQueryCommand_DockerStatsRejectsOutOfRangeLimit(t *testing.T) {
	for _, limit := range []int{501, -1} {
		_, rpcErr := buildReadQueryCommand(ReadQueryParams{Operation: readQueryDockerStats, Limit: limit})
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != "limit must be between 1 and 500" {
			t.Errorf("limit %d: rpcErr = %+v, want invalid_request %q", limit, rpcErr, "limit must be between 1 and 500")
		}
	}
}

func TestFinishDockerStatsResult(t *testing.T) {
	const five = "a\nb\nc\nd\ne\n"
	cases := []struct {
		name          string
		limit         int
		in            ReadQueryResult
		wantStdout    string
		wantTruncated bool
	}{
		{"cuts to the limit", 3, ReadQueryResult{Stdout: five, ExitCode: exitCode(0)}, "a\nb\nc\n", true},
		{"keeps output within the limit", 3, ReadQueryResult{Stdout: "a\nb\n", ExitCode: exitCode(0)}, "a\nb\n", false},
		{"exactly the limit is not truncated", 5, ReadQueryResult{Stdout: five, ExitCode: exitCode(0)}, five, false},
		{"counts an unterminated final line", 4, ReadQueryResult{Stdout: "a\nb\nc\nd\ne", ExitCode: exitCode(0), StdoutTruncated: true}, "a\nb\nc\nd\n", true},
		{"keeps the byte-cap truncation flag", 3, ReadQueryResult{Stdout: "a\nb\n", ExitCode: exitCode(0), StdoutTruncated: true}, "a\nb\n", true},
		{"leaves a failed run unchanged", 3, ReadQueryResult{Stdout: five, ExitCode: exitCode(1)}, five, false},
		{"leaves a timed-out run unchanged", 3, ReadQueryResult{Stdout: five, TimedOut: true}, five, false},
		{"leaves empty output unchanged", 3, ReadQueryResult{ExitCode: exitCode(0)}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := finishDockerStatsResult(ReadQueryParams{Operation: readQueryDockerStats, Limit: tc.limit}, tc.in)
			if got.Stdout != tc.wantStdout || got.StdoutTruncated != tc.wantTruncated {
				t.Fatalf("stdout = %q truncated = %v, want %q truncated = %v", got.Stdout, got.StdoutTruncated, tc.wantStdout, tc.wantTruncated)
			}
		})
	}
}

func queryWithStub(t *testing.T, in ReadQueryParams, result ReadQueryResult, stubErr *proto.RPCError, got *readQueryCommand) (ReadQueryResult, *proto.RPCError) {
	t.Helper()
	h := &ReadQueryHandlers{runCommand: func(_ context.Context, cmd readQueryCommand) (ReadQueryResult, *proto.RPCError) {
		*got = cmd
		return result, stubErr
	}}
	raw, _ := json.Marshal(in)
	value, rpcErr := h.Query(context.Background(), raw)
	if rpcErr != nil {
		return ReadQueryResult{}, rpcErr
	}
	return value.(ReadQueryResult), nil
}

func TestReadQueryDockerStats_AppliesTheLimitToTheRunnerOutput(t *testing.T) {
	var cmd readQueryCommand
	rows := "1\tone\n2\ttwo\n3\tthree\n4\tfour\n5\tfive\n"
	got, rpcErr := queryWithStub(t, ReadQueryParams{Operation: readQueryDockerStats, Limit: 3}, ReadQueryResult{Stdout: rows, ExitCode: exitCode(0)}, nil, &cmd)
	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	if got.Stdout != "1\tone\n2\ttwo\n3\tthree\n" || !got.StdoutTruncated {
		t.Fatalf("result = %+v, want the first 3 lines and stdout_truncated", got)
	}
	if cmd.name != "docker" || cmd.args[0] != "stats" {
		t.Fatalf("command = %+v, want docker stats", cmd)
	}
}

func TestReadQueryDockerComposeLS_ReturnsRunnerOutputUnchanged(t *testing.T) {
	var cmd readQueryCommand
	const body = `[{"Name":"web","Status":"running(2)","ConfigFiles":"/srv/web/compose.yaml"}]` + "\n"
	got, rpcErr := queryWithStub(t, ReadQueryParams{Operation: readQueryDockerComposeLS}, ReadQueryResult{Stdout: body, ExitCode: exitCode(0)}, nil, &cmd)
	if rpcErr != nil {
		t.Fatalf("Query: %+v", rpcErr)
	}
	if got.Stdout != body || got.StdoutTruncated {
		t.Fatalf("result = %+v, want stdout %q untouched", got, body)
	}
	if !reflect.DeepEqual(cmd.args, []string{"compose", "ls", "--format", "json"}) {
		t.Fatalf("args = %q", cmd.args)
	}
}

func TestReadQueryDockerOperations_PassThroughUnsupported(t *testing.T) {
	unsupported := &proto.RPCError{Code: proto.ErrUnsupported, Message: "required host utility is unavailable"}
	for _, op := range []string{readQueryDockerStats, readQueryDockerComposeLS} {
		var cmd readQueryCommand
		_, rpcErr := queryWithStub(t, ReadQueryParams{Operation: op}, ReadQueryResult{}, unsupported, &cmd)
		if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported || rpcErr.Message != unsupported.Message {
			t.Errorf("%s: rpcErr = %+v, want %+v", op, rpcErr, unsupported)
		}
	}
}
