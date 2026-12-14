package agent

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	scheduledTasksDefaultLimit = 500
	scheduledTasksMaxLimit     = 1000
	scheduledTasksNote         = "Tasks hidden from the Agent's account by ACLs are not counted; the Task Scheduler API does not report a total."

	// oleNeverRunDate is 1999-11-30 00:00:00 as an OLE date, the value Task
	// Scheduler reports for LastRunTime when a task has never run.
	oleNeverRunDate = 36494.0
)

// rawScheduledTask holds one task as Task Scheduler reports it. LastRun and
// NextRun are OLE dates (days since 1899-12-30) in the Agent's local time zone,
// kept raw so the sentinel check does not depend on the zone.
type rawScheduledTask struct {
	Name, Path string
	State      int
	Enabled    bool
	LastRun    float64
	NextRun    float64
	LastResult int32
}

type scheduledTaskScan struct {
	Tasks             []rawScheduledTask
	UnreadableFolders int
	UnreadableTasks   int
}

type scheduledTaskJSON struct {
	Name          string  `json:"name"`
	Path          string  `json:"path"`
	State         string  `json:"state"`
	Enabled       bool    `json:"enabled"`
	LastRunTime   *string `json:"last_run_time"`
	LastResult    int32   `json:"last_result"`
	LastResultHex string  `json:"last_result_hex"`
	NextRunTime   *string `json:"next_run_time"`
}

type scheduledTasksJSON struct {
	Tasks             []scheduledTaskJSON `json:"tasks"`
	VisibleCount      int                 `json:"visible_count"`
	ReturnedCount     int                 `json:"returned_count"`
	Truncated         bool                `json:"truncated"`
	UnreadableFolders int                 `json:"unreadable_folders"`
	UnreadableTasks   int                 `json:"unreadable_tasks"`
	Note              string              `json:"note"`
}

// oleDateIsSentinel reports whether v is the OLE zero date (no next run) or
// the never-run date, either of which means "no value" for both time fields.
func oleDateIsSentinel(v float64) bool {
	return v == 0 || v == oleNeverRunDate
}

// localToUTCFunc maps a wall-clock time, given as a time whose calendar fields
// are the local fields and whose location is UTC, to the real UTC instant.
type localToUTCFunc func(wall time.Time) (time.Time, error)

// oleDateToRFC3339 converts an OLE date in local wall-clock time to an RFC3339
// UTC string, or nil for a sentinel. The fraction is rounded to whole seconds
// because a float64 day count cannot hold a whole second exactly and formatting
// would otherwise truncate it to the previous second.
func oleDateToRFC3339(v float64, localToUTC localToUTCFunc) (*string, error) {
	if oleDateIsSentinel(v) {
		return nil, nil
	}
	days, frac := math.Modf(v)
	secs := int(math.Round(frac * 86400))
	wall := time.Date(1899, 12, 30+int(days), 0, 0, secs, 0, time.UTC)
	utc, err := localToUTC(wall)
	if err != nil {
		return nil, err
	}
	text := utc.UTC().Format(time.RFC3339)
	return &text, nil
}

func taskStateName(state int) string {
	switch state {
	case 1:
		return "disabled"
	case 2:
		return "queued"
	case 3:
		return "ready"
	case 4:
		return "running"
	}
	return "unknown"
}

func scheduledTasksLimit(limit int) (int, *proto.RPCError) {
	n, err := boundedInteger(limit, scheduledTasksDefaultLimit, scheduledTasksMaxLimit)
	if err != nil {
		return 0, invalidReadQuery("limit must be between 1 and 1000")
	}
	return n, nil
}

func renderScheduledTasks(scan scheduledTaskScan, limit int, localToUTC localToUTCFunc) (string, error) {
	tasks := append([]rawScheduledTask(nil), scan.Tasks...)
	sort.SliceStable(tasks, func(i, j int) bool {
		a, b := strings.ToLower(tasks[i].Path), strings.ToLower(tasks[j].Path)
		if a != b {
			return a < b
		}
		return tasks[i].Path < tasks[j].Path
	})
	if len(tasks) > limit {
		tasks = tasks[:limit]
	}
	out := scheduledTasksJSON{
		Tasks:             make([]scheduledTaskJSON, 0, len(tasks)),
		VisibleCount:      len(scan.Tasks),
		ReturnedCount:     len(tasks),
		Truncated:         len(scan.Tasks) > len(tasks),
		UnreadableFolders: scan.UnreadableFolders,
		UnreadableTasks:   scan.UnreadableTasks,
		Note:              scheduledTasksNote,
	}
	for _, t := range tasks {
		lastRun, err := oleDateToRFC3339(t.LastRun, localToUTC)
		if err != nil {
			return "", err
		}
		nextRun, err := oleDateToRFC3339(t.NextRun, localToUTC)
		if err != nil {
			return "", err
		}
		out.Tasks = append(out.Tasks, scheduledTaskJSON{
			Name: t.Name, Path: t.Path, State: taskStateName(t.State), Enabled: t.Enabled,
			LastRunTime: lastRun, NextRunTime: nextRun,
			LastResult: t.LastResult, LastResultHex: fmt.Sprintf("0x%08X", uint32(t.LastResult)),
		})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
