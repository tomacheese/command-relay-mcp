package agent

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestHistoryStore_RecordAndRetrieve(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	start := ExecutionStart{
		ExecutionID: "exec-1",
		ProcessID:   "proc-1",
		DeviceID:    "pine",
		Mode:        "write",
		Command:     "echo hi",
		Cwd:         "/tmp",
		StartedAt:   time.Now().Truncate(time.Second),
	}
	if err := store.RecordStart(context.Background(), start); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}

	got, err := store.Get("exec-1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Command != "echo hi" || got.ExitCode != nil {
		t.Fatalf("got = %+v", got)
	}

	exitCode := 0
	ended := start.StartedAt.Add(time.Second)
	if err := store.RecordEnd("exec-1", ended, &exitCode); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}

	got2, err := store.Get("exec-1")
	if err != nil {
		t.Fatalf("Get after end: %v", err)
	}
	if got2.ExitCode == nil || *got2.ExitCode != 0 {
		t.Fatalf("exit code = %v", got2.ExitCode)
	}
	if got2.EndedAt == nil {
		t.Fatal("EndedAt not set")
	}

	list, err := store.List(10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ExecutionID != "exec-1" {
		t.Fatalf("list = %+v", list)
	}
}

func TestHistoryStore_UnobservedExitCodeStaysNull(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	start := ExecutionStart{ExecutionID: "exec-2", DeviceID: "pine", Mode: "write", Command: "sleep 999", StartedAt: time.Now()}
	if err := store.RecordStart(context.Background(), start); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	// Agent crashed before observing exit; exit_code is allowed to remain
	// NULL forever in this case, so we simply never call RecordEnd.
	got, err := store.Get("exec-2")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ExitCode != nil || got.EndedAt != nil {
		t.Fatalf("got = %+v", got)
	}
}

// TestHistoryStore_PurgeOlderThan covers that executions started before
// the cutoff are deleted, while executions on or after it are kept.
func TestHistoryStore_PurgeOlderThan(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	now := time.Now()
	old := ExecutionStart{ExecutionID: "old", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: now.Add(-48 * time.Hour)}
	recent := ExecutionStart{ExecutionID: "recent", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: now}
	if err := store.RecordStart(context.Background(), old); err != nil {
		t.Fatalf("RecordStart(old): %v", err)
	}
	if err := store.RecordStart(context.Background(), recent); err != nil {
		t.Fatalf("RecordStart(recent): %v", err)
	}

	if err := store.PurgeOlderThan(now.Add(-24*time.Hour), nil); err != nil {
		t.Fatalf("PurgeOlderThan: %v", err)
	}

	if _, err := store.Get("old"); err == nil {
		t.Fatal("old execution survived the purge")
	}
	if _, err := store.Get("recent"); err != nil {
		t.Fatalf("recent execution was purged: %v", err)
	}
}

func TestHistoryStore_PurgeOlderThan_UsesCompletionTimeAndKeepsLiveProcesses(t *testing.T) {
	store, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	now := time.Now()
	cutoff := now.Add(-24 * time.Hour)
	exit0 := 0
	start := func(id, processID string, startedAgo time.Duration) {
		t.Helper()
		if err := store.RecordStart(context.Background(), ExecutionStart{ExecutionID: id, ProcessID: processID, DeviceID: "pine", Mode: "write", Command: "true", StartedAt: now.Add(-startedAgo)}); err != nil {
			t.Fatalf("RecordStart(%s): %v", id, err)
		}
	}
	end := func(id string, endedAgo time.Duration) {
		t.Helper()
		if err := store.RecordEnd(id, now.Add(-endedAgo), &exit0); err != nil {
			t.Fatalf("RecordEnd(%s): %v", id, err)
		}
	}

	start("running-long", "p-running", 72*time.Hour)
	start("finished-long-ago", "p-gone1", 72*time.Hour)
	end("finished-long-ago", 48*time.Hour)
	start("finished-just-now", "p-gone2", 72*time.Hour)
	end("finished-just-now", time.Minute)
	start("crashed", "p-gone3", 72*time.Hour)

	live := func(processID string) bool { return processID == "p-running" }
	if err := store.PurgeOlderThan(cutoff, live); err != nil {
		t.Fatalf("PurgeOlderThan: %v", err)
	}

	for id, wantKept := range map[string]bool{
		"running-long":      true,
		"finished-long-ago": false,
		"finished-just-now": true,
		"crashed":           false,
	} {
		_, err := store.Get(id)
		if kept := err == nil; kept != wantKept {
			t.Errorf("execution %s kept=%v, want %v (err=%v)", id, kept, wantKept, err)
		}
	}
}

func TestHistoryStore_PurgeOlderThan_NilLiveTreatsNothingAsLive(t *testing.T) {
	store, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	if err := store.RecordStart(context.Background(), ExecutionStart{ExecutionID: "old", ProcessID: "p", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: time.Now().Add(-72 * time.Hour)}); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	if err := store.PurgeOlderThan(time.Now().Add(-24*time.Hour), nil); err != nil {
		t.Fatalf("PurgeOlderThan: %v", err)
	}
	if _, err := store.Get("old"); err == nil {
		t.Fatal("old execution survived a purge with nil live")
	}
}

func TestHistoryStore_ListOrdersChronologicallyEvenWithZeroNanoseconds(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	// A zero-nanosecond timestamp formats with no fractional part under
	// time.RFC3339Nano, which would otherwise sort before a later
	// timestamp that does have one, under a plain string comparison.
	earlier := ExecutionStart{ExecutionID: "earlier", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)}
	later := ExecutionStart{ExecutionID: "later", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: time.Date(2024, 1, 1, 0, 0, 0, 500_000_000, time.UTC)}
	if err := store.RecordStart(context.Background(), earlier); err != nil {
		t.Fatalf("RecordStart(earlier): %v", err)
	}
	if err := store.RecordStart(context.Background(), later); err != nil {
		t.Fatalf("RecordStart(later): %v", err)
	}

	list, err := store.List(10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 || list[0].ExecutionID != "later" || list[1].ExecutionID != "earlier" {
		t.Fatalf("list = %+v, want [later, earlier] (DESC by started_at)", list)
	}
}

// TestOpenHistoryStore_UsesSingleConnectionAndNormalSynchronous pins the
// settings that keep concurrent writers from failing with SQLITE_BUSY
// when fsync is slow.
func TestOpenHistoryStore_UsesSingleConnectionAndNormalSynchronous(t *testing.T) {
	store, err := OpenHistoryStore(filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	if got := store.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("MaxOpenConnections = %d, want 1", got)
	}
	var synchronous int
	if err := store.db.QueryRow("PRAGMA synchronous;").Scan(&synchronous); err != nil {
		t.Fatalf("query synchronous: %v", err)
	}
	if synchronous != 1 {
		t.Fatalf("synchronous = %d, want 1 (NORMAL)", synchronous)
	}
}

// TestOpenHistoryStore_BusyTimeoutComesFromDSN verifies that busy_timeout
// is applied via the connection's own DSN, which also covers a connection
// the pool reopens after closing one.
func TestOpenHistoryStore_BusyTimeoutComesFromDSN(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	const n = 5
	var wg sync.WaitGroup
	results := make([]int, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = store.db.QueryRow("PRAGMA busy_timeout;").Scan(&results[i])
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("query busy_timeout on connection %d: %v", i, err)
		}
		if results[i] != 5000 {
			t.Fatalf("busy_timeout on connection %d = %d, want 5000", i, results[i])
		}
	}
}

// fakeCodedError simulates a driver error implementing the same
// interface modernc.org/sqlite's *sqlite.Error exposes (a Code()
// method), without depending on being able to force a real SQLITE_BUSY
// deterministically in a unit test.
type fakeCodedError struct{ code int }

func (e *fakeCodedError) Error() string { return fmt.Sprintf("fake sqlite error code %d", e.code) }
func (e *fakeCodedError) Code() int     { return e.code }

// TestIsSQLiteBusy_OnlyMatchesBusyCode checks retry safety: isSQLiteBusy
// must recognize SQLITE_BUSY under modernc.org/sqlite's always-on extended
// result codes (a bare code and an extended busy code alike), while not
// treating a non-busy error (e.g. a constraint violation) as retryable.
func TestIsSQLiteBusy_OnlyMatchesBusyCode(t *testing.T) {
	const sqliteBusyCode = 5           // SQLITE_BUSY
	const sqliteBusySnapshotCode = 517 // SQLITE_BUSY_SNAPSHOT, an extended code sharing primary code 5
	const sqliteConstraintCode = 19    // SQLITE_CONSTRAINT, a representative non-busy code

	if !isSQLiteBusy(&fakeCodedError{code: sqliteBusyCode}) {
		t.Fatal("isSQLiteBusy(code=5) = false, want true")
	}
	if !isSQLiteBusy(&fakeCodedError{code: sqliteBusySnapshotCode}) {
		t.Fatal("isSQLiteBusy(code=517, SQLITE_BUSY_SNAPSHOT) = false, want true")
	}
	if isSQLiteBusy(&fakeCodedError{code: sqliteConstraintCode}) {
		t.Fatal("isSQLiteBusy(code=19) = true, want false")
	}
	if isSQLiteBusy(errors.New("some unrelated error")) {
		t.Fatal("isSQLiteBusy(plain error) = true, want false")
	}
}

// TestRecordEnd_ConcurrentWritesDoNotLeaveExecutionsUnfinished verifies
// that many goroutines calling RecordStart then RecordEnd concurrently
// against one HistoryStore all complete without an unrecovered
// SQLITE_BUSY, leaving no execution with ended_at/exit_code still NULL.
func TestRecordEnd_ConcurrentWritesDoNotLeaveExecutionsUnfinished(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(dbPath)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	defer store.Close()

	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("exec-%d", i)
			start := ExecutionStart{ExecutionID: id, DeviceID: "pine", Mode: "write", Command: "echo hi", StartedAt: time.Now()}
			if err := store.RecordStart(context.Background(), start); err != nil {
				errs <- fmt.Errorf("RecordStart(%s): %w", id, err)
				return
			}
			exitCode := 0
			if err := store.RecordEnd(id, time.Now(), &exitCode); err != nil {
				errs <- fmt.Errorf("RecordEnd(%s): %w", id, err)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	list, err := store.List(n + 10)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != n {
		t.Fatalf("len(list) = %d, want %d", len(list), n)
	}
	for _, e := range list {
		if e.EndedAt == nil || e.ExitCode == nil {
			t.Fatalf("execution %s left unfinished: ended_at=%v exit_code=%v", e.ExecutionID, e.EndedAt, e.ExitCode)
		}
	}
}

// holdWriteLock takes the database write lock from a second handle until the
// returned release func runs (or the test ends).
func holdWriteLock(t *testing.T, path string) (release func()) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("db.Conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("BEGIN IMMEDIATE: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			conn.ExecContext(ctx, "ROLLBACK")
			conn.Close()
			db.Close()
		})
	}
	t.Cleanup(release)
	return release
}

func openTestHistory(t *testing.T) (*HistoryStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	store, err := OpenHistoryStore(path)
	if err != nil {
		t.Fatalf("OpenHistoryStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store, path
}

func testStart(id string) ExecutionStart {
	return ExecutionStart{ExecutionID: id, DeviceID: "pine", Mode: "write", Command: "true", StartedAt: time.Now()}
}

func TestRecordStart_ContextBoundsBusyWait(t *testing.T) {
	store, path := openTestHistory(t)
	holdWriteLock(t, path)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	begin := time.Now()
	err := store.RecordStart(ctx, testStart("bounded"))
	if elapsed := time.Since(begin); elapsed > 1300*time.Millisecond {
		t.Fatalf("RecordStart took %v, want under 1.3s", elapsed)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestRecordStart_RetriesBusy(t *testing.T) {
	store, path := openTestHistory(t)
	// A short busy_timeout makes the driver give up quickly so the lock
	// outlasts it and only the retry loop can recover.
	if _, err := store.db.Exec("PRAGMA busy_timeout=50"); err != nil {
		t.Fatalf("set busy_timeout: %v", err)
	}
	release := holdWriteLock(t, path)
	go func() {
		time.Sleep(200 * time.Millisecond)
		release()
	}()

	begin := time.Now()
	if err := store.RecordStart(context.Background(), testStart("retried")); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	if elapsed := time.Since(begin); elapsed < 100*time.Millisecond {
		t.Fatalf("RecordStart took %v, the lock was not held long enough to exercise the retry", elapsed)
	}
	if _, err := store.Get("retried"); err != nil {
		t.Fatalf("Get: %v", err)
	}
}

func TestRecordStart_GivesUpAfterRetryCeiling(t *testing.T) {
	store, path := openTestHistory(t)
	if _, err := store.db.Exec("PRAGMA busy_timeout=50"); err != nil {
		t.Fatalf("set busy_timeout: %v", err)
	}
	holdWriteLock(t, path)

	err := store.RecordStart(context.Background(), testStart("gave-up"))
	if err == nil || !isSQLiteBusy(err) {
		t.Fatalf("err = %v, want a SQLITE_BUSY error", err)
	}
}

func TestRecordStart_NonBusyErrorIsNotRetried(t *testing.T) {
	store, _ := openTestHistory(t)
	if err := store.RecordStart(context.Background(), testStart("dup")); err != nil {
		t.Fatalf("first RecordStart: %v", err)
	}

	begin := time.Now()
	err := store.RecordStart(context.Background(), testStart("dup"))
	if err == nil || isSQLiteBusy(err) {
		t.Fatalf("err = %v, want a non-busy constraint error", err)
	}
	if elapsed := time.Since(begin); elapsed >= busyRetryDelay {
		t.Fatalf("RecordStart took %v, a non-busy error must not wait for a retry", elapsed)
	}
}
