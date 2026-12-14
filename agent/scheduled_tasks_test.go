package agent

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

var oleEpoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)

func oleDays(t time.Time) float64 { return t.Sub(oleEpoch).Hours() / 24 }

// inLocation returns a localToUTCFunc that reads the wall fields in loc.
func inLocation(loc *time.Location) localToUTCFunc {
	return func(w time.Time) (time.Time, error) {
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), 0, loc).UTC(), nil
	}
}

func failIfCalled(t *testing.T) localToUTCFunc {
	return func(time.Time) (time.Time, error) {
		t.Fatal("localToUTC must not be called for a sentinel")
		return time.Time{}, nil
	}
}

func TestOLEDateSentinels(t *testing.T) {
	if got := oleDays(time.Date(1999, 11, 30, 0, 0, 0, 0, time.UTC)); got != oleNeverRunDate {
		t.Fatalf("oleNeverRunDate = %v, want %v", oleNeverRunDate, got)
	}
	for _, v := range []float64{0, oleNeverRunDate} {
		if !oleDateIsSentinel(v) {
			t.Fatalf("%v should be a sentinel", v)
		}
		if got, err := oleDateToRFC3339(v, failIfCalled(t)); got != nil || err != nil {
			t.Fatalf("%v should normalise to (nil, nil), got %v, %v", v, got, err)
		}
	}
	if oleDateIsSentinel(oleNeverRunDate + 0.5) {
		t.Fatal("a real time on the sentinel day must not be a sentinel")
	}
}

func TestOLEDateToRFC3339ConvertsLocalToUTC(t *testing.T) {
	jst := inLocation(time.FixedZone("JST", 9*3600))
	// 2026-12-01 12:00:00 JST is 03:00:00 UTC.
	v := oleDays(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	got, err := oleDateToRFC3339(v, jst)
	if err != nil || got == nil || *got != "2026-12-01T03:00:00Z" {
		t.Fatalf("got %v, %v, want 2026-12-01T03:00:00Z", got, err)
	}
}

func TestOLEDateToRFC3339RoundsToWholeSecond(t *testing.T) {
	jst := inLocation(time.FixedZone("JST", 9*3600))
	v := oleDays(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	below, above := math.Nextafter(v, math.Inf(-1)), math.Nextafter(v, math.Inf(1))
	if below == v || above == v {
		t.Fatal("neighbouring floats must differ from the exact value")
	}
	for _, in := range []float64{below, v, above} {
		got, err := oleDateToRFC3339(in, jst)
		if err != nil || got == nil || *got != "2026-12-01T03:00:00Z" {
			t.Fatalf("oleDateToRFC3339(%v) = %v, %v, want 2026-12-01T03:00:00Z", in, got, err)
		}
	}
}

func TestOLEDateToRFC3339AcrossDSTChange(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	conv := inLocation(loc)
	walls := []time.Time{
		time.Date(2026, 3, 8, 1, 0, 0, 0, time.UTC), time.Date(2026, 3, 8, 3, 30, 0, 0, time.UTC),
		time.Date(2026, 11, 1, 0, 30, 0, 0, time.UTC), time.Date(2026, 11, 1, 2, 30, 0, 0, time.UTC),
	}
	for _, w := range walls {
		want := time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), 0, 0, loc).UTC().Format(time.RFC3339)
		got, err := oleDateToRFC3339(oleDays(w), conv)
		if err != nil || got == nil || *got != want {
			t.Errorf("wall %v: got %v, %v, want %s", w, got, err, want)
		}
	}
}

func TestRenderScheduledTasksReturnsConversionError(t *testing.T) {
	boom := errors.New("zone unavailable")
	scan := scheduledTaskScan{Tasks: []rawScheduledTask{{Name: "a", Path: ``, LastRun: oleDays(time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC))}}}
	_, err := renderScheduledTasks(scan, 10, func(time.Time) (time.Time, error) { return time.Time{}, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

func TestTaskStateName(t *testing.T) {
	for state, want := range map[int]string{0: "unknown", 1: "disabled", 2: "queued", 3: "ready", 4: "running", 5: "unknown", -1: "unknown"} {
		if got := taskStateName(state); got != want {
			t.Errorf("taskStateName(%d) = %q, want %q", state, got, want)
		}
	}
}

type renderedScheduledTasks struct {
	Tasks []struct {
		Name          string  `json:"name"`
		Path          string  `json:"path"`
		State         string  `json:"state"`
		Enabled       bool    `json:"enabled"`
		LastRunTime   *string `json:"last_run_time"`
		LastResult    int32   `json:"last_result"`
		LastResultHex string  `json:"last_result_hex"`
		NextRunTime   *string `json:"next_run_time"`
	} `json:"tasks"`
	VisibleCount      int    `json:"visible_count"`
	ReturnedCount     int    `json:"returned_count"`
	Truncated         bool   `json:"truncated"`
	UnreadableFolders int    `json:"unreadable_folders"`
	UnreadableTasks   int    `json:"unreadable_tasks"`
	Note              string `json:"note"`
}

func renderForTest(t *testing.T, scan scheduledTaskScan, limit int) (renderedScheduledTasks, string) {
	t.Helper()
	text, err := renderScheduledTasks(scan, limit, inLocation(time.UTC))
	if err != nil {
		t.Fatalf("renderScheduledTasks: %v", err)
	}
	var out renderedScheduledTasks
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, text)
	}
	return out, text
}

func TestRenderScheduledTasksFieldsAndNulls(t *testing.T) {
	scan := scheduledTaskScan{
		Tasks: []rawScheduledTask{{
			Name: "Job", Path: `\Folder\Job`, State: 3, Enabled: true,
			LastRun: oleNeverRunDate, NextRun: 0, LastResult: 0x41303,
		}, {
			Name: "Failed", Path: `\Folder\Failed`, State: 1, Enabled: false,
			LastRun: oleDays(time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)), NextRun: oleDays(time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)),
			LastResult: -2147024894, // 0x80070002
		}},
		UnreadableFolders: 2, UnreadableTasks: 1,
	}
	out, _ := renderForTest(t, scan, 10)
	if out.VisibleCount != 2 || out.ReturnedCount != 2 || out.Truncated || out.UnreadableFolders != 2 || out.UnreadableTasks != 1 || out.Note != scheduledTasksNote {
		t.Fatalf("unexpected summary: %+v", out)
	}
	failed, job := out.Tasks[0], out.Tasks[1] // sorted by path: Failed < Job
	if job.LastRunTime != nil || job.NextRunTime != nil || job.State != "ready" || !job.Enabled || job.LastResultHex != "0x00041303" {
		t.Fatalf("never-run task rendered wrong: %+v", job)
	}
	if failed.LastRunTime == nil || *failed.LastRunTime != "2026-12-01T03:00:00Z" || failed.NextRunTime == nil || *failed.NextRunTime != "2026-12-02T03:00:00Z" {
		t.Fatalf("times rendered wrong: %+v", failed)
	}
	if failed.LastResultHex != "0x80070002" || failed.LastResult != -2147024894 || failed.State != "disabled" {
		t.Fatalf("result rendered wrong: %+v", failed)
	}
}

func TestRenderScheduledTasksSortsAndTruncates(t *testing.T) {
	scan := scheduledTaskScan{Tasks: []rawScheduledTask{
		{Name: "b", Path: `\b`}, {Name: "B", Path: `\B`}, {Name: "a", Path: `\a`}, {Name: "c", Path: `\c`},
	}}
	out, _ := renderForTest(t, scan, 3)
	var paths []string
	for _, task := range out.Tasks {
		paths = append(paths, task.Path)
	}
	// Case-insensitive order with an exact-path tie-break: a, B, b, c.
	if len(paths) != 3 || paths[0] != `\a` || paths[1] != `\B` || paths[2] != `\b` {
		t.Fatalf("paths = %v", paths)
	}
	if out.VisibleCount != 4 || out.ReturnedCount != 3 || !out.Truncated {
		t.Fatalf("truncation summary wrong: %+v", out)
	}
}

func TestRenderScheduledTasksEmptyIsArray(t *testing.T) {
	out, text := renderForTest(t, scheduledTaskScan{}, 10)
	if out.Tasks == nil || len(out.Tasks) != 0 || out.VisibleCount != 0 || out.Truncated {
		t.Fatalf("unexpected empty result: %+v", out)
	}
	if !json.Valid([]byte(text)) || !strings.Contains(text, `"tasks":[]`) {
		t.Fatalf("tasks must render as []: %s", text)
	}
}

func TestScheduledTasksLimit(t *testing.T) {
	for in, want := range map[int]int{0: 500, 1: 1, 1000: 1000} {
		got, rpcErr := scheduledTasksLimit(in)
		if rpcErr != nil || got != want {
			t.Errorf("scheduledTasksLimit(%d) = %d, %v; want %d", in, got, rpcErr, want)
		}
	}
	for _, in := range []int{-1, 1001} {
		if _, rpcErr := scheduledTasksLimit(in); rpcErr == nil || rpcErr.Message != "limit must be between 1 and 1000" {
			t.Errorf("scheduledTasksLimit(%d) error = %v", in, rpcErr)
		}
	}
}
