package agent

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	_ "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// ExecutionStart is the row written when a command/process begins
// (minus stdout/stderr/stdin, which are never persisted).
type ExecutionStart struct {
	ExecutionID     string
	ProcessID       string
	DeviceID        string
	Mode            string // "read" | "write" | "process"
	Command         string
	Cwd             string
	StartedAt       time.Time
	ClientContextID string // best-effort; empty means NULL
	ClientSubject   string
}

// Execution is one row of the executions table.
type Execution struct {
	ExecutionID     string
	ProcessID       string
	DeviceID        string
	Mode            string
	Command         string
	Cwd             string
	StartedAt       time.Time
	EndedAt         *time.Time
	ExitCode        *int
	ClientContextID string
	ClientSubject   string
	// TreeTerminated is set when the Agent ended this execution's process
	// tree (kill_on_timeout or process_terminate); TerminatedProcesses is
	// how many processes were alive then, nil when that was unknown.
	TreeTerminated      bool `json:"tree_terminated,omitempty"`
	TerminatedProcesses *int `json:"terminated_processes,omitempty"`
}

const schema = `
CREATE TABLE IF NOT EXISTS executions (
  execution_id      TEXT PRIMARY KEY,
  process_id        TEXT,
  device_id         TEXT NOT NULL,
  mode              TEXT NOT NULL,
  command           TEXT NOT NULL,
  cwd               TEXT,
  started_at        TEXT NOT NULL,
  ended_at          TEXT,
  exit_code         INTEGER,
  client_context_id TEXT,
  client_subject    TEXT,
  tree_terminated      INTEGER,
  terminated_processes INTEGER
);
CREATE INDEX IF NOT EXISTS idx_executions_started_at ON executions(started_at);
CREATE INDEX IF NOT EXISTS idx_executions_process_id ON executions(process_id);
CREATE INDEX IF NOT EXISTS idx_executions_client_context_id ON executions(client_context_id);
`

type HistoryStore struct {
	db        *sql.DB
	retention time.Duration // set by StartGC; zero until then
}

// historyTimeLayout formats timestamps with a fixed-width, always-present
// 9-digit fractional second, unlike time.RFC3339Nano (which omits the
// fraction entirely when it is zero). List/PurgeOlderThan compare these
// strings lexicographically, which only matches chronological order
// when every value has the same width; time.Parse(time.RFC3339Nano, ...)
// still reads this format back correctly.
const historyTimeLayout = "2006-01-02T15:04:05.000000000Z07:00"

func OpenHistoryStore(path string) (*HistoryStore, error) {
	// Pragmas go through the DSN because modernc.org/sqlite applies them to
	// every physical connection as it opens. One pooled connection makes
	// writers queue in-process: with several, a slow fsync leaves waiters
	// on the SQLite file lock past busy_timeout and they fail with
	// SQLITE_BUSY. synchronous=NORMAL keeps that queue fast, at the cost of
	// the newest rows on power loss (WAL never corrupts).
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	if err := addMissingColumns(db); err != nil {
		db.Close()
		return nil, err
	}
	return &HistoryStore{db: db}, nil
}

// addMissingColumns upgrades a database created before the termination
// columns existed; CREATE TABLE IF NOT EXISTS leaves its table untouched.
func addMissingColumns(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(executions)`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var (
			cid         int
			name, typ   string
			notNull, pk int
			dflt        sql.NullString
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		have[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, col := range []string{"tree_terminated", "terminated_processes"} {
		if have[col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE executions ADD COLUMN ` + col + ` INTEGER`); err != nil {
			return err
		}
	}
	return nil
}

// Retention is the retention passed to StartGC, or zero if StartGC has not run.
func (s *HistoryStore) Retention() time.Duration { return s.retention }

func (s *HistoryStore) Close() error { return s.db.Close() }

// RecordStart bounds both the write and its SQLITE_BUSY retries by ctx, so
// a caller with a timeout budget never waits on the store past it.
func (s *HistoryStore) RecordStart(ctx context.Context, e ExecutionStart) error {
	return s.execBusyRetry(ctx,
		`INSERT INTO executions
		 (execution_id, process_id, device_id, mode, command, cwd, started_at, client_context_id, client_subject)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ExecutionID, e.ProcessID, e.DeviceID, e.Mode, e.Command, e.Cwd,
		e.StartedAt.UTC().Format(historyTimeLayout),
		nullIfEmpty(e.ClientContextID), nullIfEmpty(e.ClientSubject),
	)
}

// terminationRecordBudget bounds RecordTermination's write and retries.
const terminationRecordBudget = 2 * time.Second

const (
	// busyMaxRetries and busyRetryDelay bound the SQLITE_BUSY retry of
	// RecordStart and RecordEnd to a small, fixed ceiling on top of the
	// busy_timeout already applied per statement.
	busyMaxRetries = 3
	busyRetryDelay = 100 * time.Millisecond
)

// isSQLiteBusy reports whether err is SQLITE_BUSY or one of its
// extended result codes (SQLITE_BUSY_RECOVERY, SQLITE_BUSY_SNAPSHOT,
// SQLITE_BUSY_TIMEOUT) — modernc.org/sqlite always enables extended
// result codes, so a busy condition under WAL mode or a busy_timeout
// expiry is reported unmasked and must be masked back to its primary
// code before comparison. This is the only error execBusyRetry retries —
// anything else (constraint violation, I/O error, corruption) is
// returned to the caller immediately instead of being silently
// retried away.
func isSQLiteBusy(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code()&0xff == sqlite3.SQLITE_BUSY
}

func (s *HistoryStore) RecordEnd(executionID string, endedAt time.Time, exitCode *int) error {
	return s.execBusyRetry(context.Background(),
		`UPDATE executions SET ended_at = ?, exit_code = ? WHERE execution_id = ?`,
		endedAt.UTC().Format(historyTimeLayout), exitCode, executionID,
	)
}

// RecordTermination marks the execution of processID as having had its
// process tree terminated. alive is the tree size at that moment, 0 meaning
// nothing was left to terminate (nothing is recorded) and -1 unknown. It
// updates by process ID rather than by execution ID so it does not depend on
// whether RecordEnd already ran, and a missing row is not an error.
func (s *HistoryStore) RecordTermination(processID string, alive int) error {
	if alive == 0 {
		return nil
	}
	var count any
	if alive > 0 {
		count = alive
	}
	// Bounded because kill-on-timeout calls this before replying, and a
	// locked database must not hold that reply for the full busy wait.
	ctx, cancel := context.WithTimeout(context.Background(), terminationRecordBudget)
	defer cancel()
	return s.execBusyRetry(ctx,
		`UPDATE executions SET tree_terminated = 1, terminated_processes = ? WHERE process_id = ?`,
		count, processID,
	)
}

// execBusyRetry runs one write and retries only SQLITE_BUSY. Once ctx is
// done it returns ctx.Err() instead of the driver's error, because the
// driver can report an aborted busy wait as SQLITE_BUSY itself.
func (s *HistoryStore) execBusyRetry(ctx context.Context, query string, args ...any) error {
	var err error
	for attempt := 0; attempt <= busyMaxRetries; attempt++ {
		_, err = s.db.ExecContext(ctx, query, args...)
		if err == nil {
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if !isSQLiteBusy(err) {
			return err
		}
		if attempt < busyMaxRetries {
			timer := time.NewTimer(busyRetryDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	return err
}

func (s *HistoryStore) Get(executionID string) (*Execution, error) {
	row := s.db.QueryRow(
		`SELECT execution_id, process_id, device_id, mode, command, cwd, started_at, ended_at, exit_code, client_context_id, client_subject, tree_terminated, terminated_processes
		 FROM executions WHERE execution_id = ?`, executionID)
	return scanExecution(row)
}

func (s *HistoryStore) List(limit int) ([]Execution, error) {
	rows, err := s.db.Query(
		`SELECT execution_id, process_id, device_id, mode, command, cwd, started_at, ended_at, exit_code, client_context_id, client_subject, tree_terminated, terminated_processes
		 FROM executions ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Execution{}
	for rows.Next() {
		e, err := scanExecution(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanExecution(row scanner) (*Execution, error) {
	var (
		e                              Execution
		startedAt                      string
		endedAt, clientCtx, clientSubj sql.NullString
		exitCode                       sql.NullInt64
		treeTerminated, terminatedProc sql.NullInt64
	)
	if err := row.Scan(&e.ExecutionID, &e.ProcessID, &e.DeviceID, &e.Mode, &e.Command, &e.Cwd,
		&startedAt, &endedAt, &exitCode, &clientCtx, &clientSubj, &treeTerminated, &terminatedProc); err != nil {
		return nil, err
	}
	t, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return nil, err
	}
	e.StartedAt = t
	if endedAt.Valid {
		et, err := time.Parse(time.RFC3339Nano, endedAt.String)
		if err != nil {
			return nil, err
		}
		e.EndedAt = &et
	}
	if exitCode.Valid {
		ec := int(exitCode.Int64)
		e.ExitCode = &ec
	}
	e.ClientContextID = clientCtx.String
	e.ClientSubject = clientSubj.String
	e.TreeTerminated = treeTerminated.Int64 != 0
	if terminatedProc.Valid {
		n := int(terminatedProc.Int64)
		e.TerminatedProcesses = &n
	}
	return &e, nil
}

// PurgeOlderThan deletes executions that finished before cutoff, or that
// started before it and never recorded an end. A row whose process
// satisfies live is kept regardless of age; a nil live keeps nothing.
func (s *HistoryStore) PurgeOlderThan(cutoff time.Time, live func(processID string) bool) error {
	rows, err := s.db.Query(
		`SELECT execution_id, process_id FROM executions WHERE COALESCE(ended_at, started_at) < ?`,
		cutoff.UTC().Format(historyTimeLayout))
	if err != nil {
		return err
	}
	var expired []string
	for rows.Next() {
		var id string
		var processID sql.NullString
		if err := rows.Scan(&id, &processID); err != nil {
			rows.Close()
			return err
		}
		if live != nil && processID.Valid && processID.String != "" && live(processID.String) {
			continue
		}
		expired = append(expired, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range expired {
		if _, err := tx.Exec(`DELETE FROM executions WHERE execution_id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// StartGC periodically purges executions older than retention, measured
// from when they finished (see PurgeOlderThan). Call once per Agent process.
func (s *HistoryStore) StartGC(ctx context.Context, retention, interval time.Duration, live func(processID string) bool) {
	s.retention = retention
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := s.PurgeOlderThan(time.Now().Add(-retention), live); err != nil {
					log.Printf("agent: history retention purge failed: %v", err)
				}
			}
		}
	}()
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
