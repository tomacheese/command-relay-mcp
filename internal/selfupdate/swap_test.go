package selfupdate

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeService records calls and lets a test decide how each one ends. A start
// callback may inspect the file system, so tests can assert which binary was
// in place when the service was started.
type fakeService struct {
	calls    []string
	stopErr  error
	stopErrs []error        // when set, consumed one per Stop call instead of stopErr
	starts   []func() error // consumed one per Start call; empty means success
}

func (f *fakeService) Stop(time.Duration) error {
	f.calls = append(f.calls, "stop")
	if len(f.stopErrs) > 0 {
		next := f.stopErrs[0]
		f.stopErrs = f.stopErrs[1:]
		return next
	}
	return f.stopErr
}

func (f *fakeService) Start(time.Duration) error {
	f.calls = append(f.calls, "start")
	if len(f.starts) == 0 {
		return nil
	}
	next := f.starts[0]
	f.starts = f.starts[1:]
	return next()
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func setup(t *testing.T) (target, staged string) {
	t.Helper()
	dir := t.TempDir()
	target = filepath.Join(dir, "agent.exe")
	staged = target + ".new"
	writeFile(t, target, "old version")
	writeFile(t, staged, "new version")
	return target, staged
}

func equalCalls(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestSwapBinaries_Success(t *testing.T) {
	target, staged := setup(t)
	service := &fakeService{}

	if err := swapBinaries(service, target, staged, func() { t.Error("onRollback must not run after a successful update") }); err != nil {
		t.Fatalf("swapBinaries: %v", err)
	}
	if !equalCalls(service.calls, []string{"stop", "start"}) {
		t.Fatalf("calls = %v", service.calls)
	}
	if got := readFile(t, target); got != "new version" {
		t.Fatalf("target = %q, want the new version", got)
	}
	if got := readFile(t, target+".old"); got != "old version" {
		t.Fatalf(".old = %q, want the previous version kept for rollback", got)
	}
	if exists(staged) {
		t.Fatal("staged file should have been moved into place")
	}
}

func TestSwapBinaries_StopFailureChangesNothing(t *testing.T) {
	target, staged := setup(t)
	service := &fakeService{stopErr: errors.New("access denied")}

	err := swapBinaries(service, target, staged, func() { t.Error("onRollback must not run when nothing was changed") })
	if err == nil || err.Error() != "stop the service (nothing was changed): access denied" {
		t.Fatalf("error = %v", err)
	}
	if !equalCalls(service.calls, []string{"stop"}) {
		t.Fatalf("calls = %v, want only a stop attempt", service.calls)
	}
	if got := readFile(t, target); got != "old version" {
		t.Fatalf("target = %q, want the old version untouched", got)
	}
	if got := readFile(t, staged); got != "new version" {
		t.Fatalf("staged = %q, want it left in place", got)
	}
}

func TestSwapBinaries_RollsBackWhenNewVersionDoesNotStart(t *testing.T) {
	target, staged := setup(t)
	var runningWhenStarted []string
	service := &fakeService{}
	record := func(fail bool) func() error {
		return func() error {
			runningWhenStarted = append(runningWhenStarted, readFile(t, target))
			if fail {
				return errors.New("did not reach RUNNING")
			}
			return nil
		}
	}
	service.starts = []func() error{record(true), record(false)}

	onRollback := func() {
		service.calls = append(service.calls, "onRollback")
		if got := readFile(t, target); got != "old version" {
			t.Errorf("onRollback ran while target = %q, want the old version already restored", got)
		}
	}
	err := swapBinaries(service, target, staged, onRollback)
	if err == nil {
		t.Fatal("expected an error describing the rollback")
	}
	if want := "the new version did not reach RUNNING, rolled back to the previous binary: did not reach RUNNING"; err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if !equalCalls(service.calls, []string{"stop", "start", "stop", "onRollback", "start"}) {
		t.Fatalf("calls = %v, want the failure recorded before the old version is started", service.calls)
	}
	if !equalCalls(runningWhenStarted, []string{"new version", "old version"}) {
		t.Fatalf("binaries at start = %v, want new then old", runningWhenStarted)
	}
	if got := readFile(t, target); got != "old version" {
		t.Fatalf("target = %q, want the old version restored", got)
	}
	if got := readFile(t, target+".failed"); got != "new version" {
		t.Fatalf(".failed = %q, want the failed version set aside", got)
	}
}

func TestSwapBinaries_RollbackDoesNotStartWhenStopFails(t *testing.T) {
	target, staged := setup(t)
	service := &fakeService{
		stopErrs: []error{nil, errors.New("not valid for this service")},
		starts:   []func() error{func() error { return errors.New("still start pending") }},
	}
	rolledBack := false
	err := swapBinaries(service, target, staged, func() { rolledBack = true })
	want := "the new version did not reach RUNNING, rolled back to the previous binary: still start pending\n" +
		"not valid for this service\n" +
		"the service was not restarted because it could not be stopped"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	if !equalCalls(service.calls, []string{"stop", "start", "stop"}) {
		t.Fatalf("calls = %v, want no start after the failed stop", service.calls)
	}
	if !rolledBack {
		t.Fatal("onRollback did not run")
	}
	if got := readFile(t, target); got != "old version" {
		t.Fatalf("target = %q, want the old version restored", got)
	}
	if got := readFile(t, target+".failed"); got != "new version" {
		t.Fatalf(".failed = %q, want the failed version set aside", got)
	}
}

func TestSwapBinaries_RemovesStaleBackups(t *testing.T) {
	target, staged := setup(t)
	writeFile(t, target+".old", "ancient")
	writeFile(t, target+".failed", "broken")

	if err := swapBinaries(&fakeService{}, target, staged, func() {}); err != nil {
		t.Fatalf("swapBinaries: %v", err)
	}
	if got := readFile(t, target+".old"); got != "old version" {
		t.Fatalf(".old = %q, want the version replaced by this update", got)
	}
	if exists(target + ".failed") {
		t.Fatal("stale .failed file should have been removed")
	}
}

func TestSwapBinaries_MissingStagedFileRestoresOldBinary(t *testing.T) {
	target, staged := setup(t)
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	service := &fakeService{}

	err := swapBinaries(service, target, staged, func() { t.Error("onRollback must not run: no new version was installed") })
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := readFile(t, target); got != "old version" {
		t.Fatalf("target = %q, want the old version back in place", got)
	}
	if !equalCalls(service.calls, []string{"stop", "start"}) {
		t.Fatalf("calls = %v, want the service restarted on the old binary", service.calls)
	}
}
