package agent

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

var errTransient = errors.New("transient")

func isErrTransient(err error) bool { return errors.Is(err, errTransient) }

func TestRetryRenameSucceedsAfterTransientFailures(t *testing.T) {
	calls := 0
	var sleeps []time.Duration
	rename := func(string, string) error {
		calls++
		if calls <= 2 {
			return errTransient
		}
		return nil
	}
	err := retryRename(rename, isErrTransient, func(d time.Duration) { sleeps = append(sleeps, d) }, "a", "b")
	if err != nil {
		t.Fatalf("retryRename() = %v, want nil", err)
	}
	if calls != 3 {
		t.Errorf("rename calls = %d, want 3", calls)
	}
	if want := []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}; !reflect.DeepEqual(sleeps, want) {
		t.Errorf("sleeps = %v, want %v", sleeps, want)
	}
}

func TestRetryRenameGivesUpAfterMaxAttempts(t *testing.T) {
	calls := 0
	var sleeps []time.Duration
	rename := func(string, string) error {
		calls++
		return errTransient
	}
	err := retryRename(rename, isErrTransient, func(d time.Duration) { sleeps = append(sleeps, d) }, "a", "b")
	if !errors.Is(err, errTransient) {
		t.Fatalf("retryRename() = %v, want %v", err, errTransient)
	}
	if calls != 10 {
		t.Errorf("rename calls = %d, want 10", calls)
	}
	var want []time.Duration
	for i := 1; i <= 9; i++ {
		want = append(want, time.Duration(i)*10*time.Millisecond)
	}
	if !reflect.DeepEqual(sleeps, want) {
		t.Errorf("sleeps = %v, want %v", sleeps, want)
	}
}

func TestRetryRenameReturnsNonTransientErrorImmediately(t *testing.T) {
	calls := 0
	sleeps := 0
	rename := func(string, string) error {
		calls++
		return os.ErrPermission
	}
	err := retryRename(rename, isErrTransient, func(time.Duration) { sleeps++ }, "a", "b")
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("retryRename() = %v, want %v", err, os.ErrPermission)
	}
	if calls != 1 || sleeps != 0 {
		t.Errorf("calls = %d, sleeps = %d, want 1 and 0", calls, sleeps)
	}
}

func TestRenameReplacingMatchesOsRename(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "from")
	to := filepath.Join(dir, "to")
	if err := os.WriteFile(from, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := renameReplacing(from, to); err != nil {
		t.Fatalf("renameReplacing() = %v, want nil", err)
	}
	if got, err := os.ReadFile(to); err != nil || string(got) != "new" {
		t.Errorf("destination = %q, %v, want %q", got, err, "new")
	}

	missing := filepath.Join(dir, "missing")
	gotErr := renameReplacing(missing, filepath.Join(dir, "other"))
	wantErr := os.Rename(missing, filepath.Join(dir, "other"))
	if gotErr == nil || gotErr.Error() != wantErr.Error() {
		t.Errorf("renameReplacing(missing) = %v, want %v", gotErr, wantErr)
	}
}
