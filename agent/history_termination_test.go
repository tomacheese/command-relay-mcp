package agent

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func startRow(t *testing.T, s *HistoryStore, execID, procID string) {
	t.Helper()
	err := s.RecordStart(context.Background(), ExecutionStart{
		ExecutionID: execID, ProcessID: procID, DeviceID: "d", Mode: "write",
		Command: "x", StartedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
}

func TestHistoryStore_RecordTerminationStoresCountAndFlag(t *testing.T) {
	s, err := OpenHistoryStore(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	startRow(t, s, "e1", "p1")

	if err := s.RecordTermination("p1", 3); err != nil {
		t.Fatalf("RecordTermination: %v", err)
	}
	got, err := s.Get("e1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.TreeTerminated || got.TerminatedProcesses == nil || *got.TerminatedProcesses != 3 {
		t.Fatalf("got TreeTerminated=%v TerminatedProcesses=%v, want true and 3", got.TreeTerminated, got.TerminatedProcesses)
	}
}

func TestHistoryStore_RecordTerminationUnknownCountIsNull(t *testing.T) {
	s, err := OpenHistoryStore(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	startRow(t, s, "e1", "p1")

	if err := s.RecordTermination("p1", -1); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("e1")
	if !got.TreeTerminated || got.TerminatedProcesses != nil {
		t.Fatalf("got TreeTerminated=%v TerminatedProcesses=%v, want true and nil", got.TreeTerminated, got.TerminatedProcesses)
	}
}

func TestHistoryStore_RecordTerminationEmptyTreeRecordsNothingAndKeepsEarlierFlag(t *testing.T) {
	s, err := OpenHistoryStore(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	startRow(t, s, "e1", "p1")
	startRow(t, s, "e2", "p2")

	if err := s.RecordTermination("p1", 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get("e1"); got.TreeTerminated || got.TerminatedProcesses != nil {
		t.Fatalf("empty tree recorded %+v", got)
	}

	if err := s.RecordTermination("p2", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTermination("p2", 0); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get("e2")
	if !got.TreeTerminated || got.TerminatedProcesses == nil || *got.TerminatedProcesses != 2 {
		t.Fatalf("a later empty-tree call changed the record: %+v", got)
	}
}

func TestHistoryStore_RecordTerminationUnknownProcessIsNotAnError(t *testing.T) {
	s, err := OpenHistoryStore(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecordTermination("no-such-process", 2); err != nil {
		t.Fatalf("RecordTermination for a missing row: %v", err)
	}
}

func TestHistoryStore_OpensDatabaseWithoutTerminationColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = old.Exec(`CREATE TABLE executions (
  execution_id TEXT PRIMARY KEY, process_id TEXT, device_id TEXT NOT NULL, mode TEXT NOT NULL,
  command TEXT NOT NULL, cwd TEXT, started_at TEXT NOT NULL, ended_at TEXT, exit_code INTEGER,
  client_context_id TEXT, client_subject TEXT);
INSERT INTO executions (execution_id, process_id, device_id, mode, command, cwd, started_at)
VALUES ('old-1', 'old-p', 'd', 'write', 'echo old', '', '2026-01-01T00:00:00.000000000Z')`)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()

	s, err := OpenHistoryStore(path)
	if err != nil {
		t.Fatalf("OpenHistoryStore on an old database: %v", err)
	}
	defer s.Close()
	before, err := s.Get("old-1")
	if err != nil || before.Command != "echo old" || before.TreeTerminated {
		t.Fatalf("old row = %+v, err = %v", before, err)
	}
	if err := s.RecordTermination("old-p", 3); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Get("old-1")
	if !after.TreeTerminated || after.TerminatedProcesses == nil || *after.TerminatedProcesses != 3 {
		t.Fatalf("after = %+v", after)
	}

	s.Close()
	reopened, err := OpenHistoryStore(path)
	if err != nil {
		t.Fatalf("reopening an already upgraded database: %v", err)
	}
	reopened.Close()
}
