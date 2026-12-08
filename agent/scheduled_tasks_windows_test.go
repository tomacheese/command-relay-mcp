package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func queryScheduledTasksForTest(t *testing.T, params string) (ReadQueryResult, renderedScheduledTasks) {
	t.Helper()
	got, rpcErr := NewReadQueryHandlers().Query(context.Background(), json.RawMessage(params))
	if rpcErr != nil {
		t.Fatalf("scheduled_tasks %s: %+v", params, rpcErr)
	}
	result, ok := got.(ReadQueryResult)
	if !ok {
		t.Fatalf("result type = %T, want ReadQueryResult", got)
	}
	var out renderedScheduledTasks
	if err := json.Unmarshal([]byte(result.Stdout), &out); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, result.Stdout)
	}
	return result, out
}

func TestScheduledTasksReadsRealTaskScheduler(t *testing.T) {
	_, out := queryScheduledTasksForTest(t, `{"operation":"scheduled_tasks"}`)
	if out.VisibleCount < 1 {
		t.Fatalf("visible_count = %d, want at least one task on a Windows host", out.VisibleCount)
	}
	if out.ReturnedCount != len(out.Tasks) {
		t.Fatalf("returned_count = %d, len(tasks) = %d", out.ReturnedCount, len(out.Tasks))
	}
	states := map[string]bool{"unknown": true, "disabled": true, "queued": true, "ready": true, "running": true}
	for _, task := range out.Tasks {
		if !strings.HasPrefix(task.Path, `\`) || task.Name == "" || !states[task.State] {
			t.Fatalf("malformed task: %+v", task)
		}
	}
}

func TestScheduledTasksLimitOnWindows(t *testing.T) {
	_, out := queryScheduledTasksForTest(t, `{"operation":"scheduled_tasks","limit":1}`)
	if out.ReturnedCount != 1 || len(out.Tasks) != 1 {
		t.Fatalf("returned_count = %d, tasks = %d, want 1", out.ReturnedCount, len(out.Tasks))
	}
	if out.Truncated != (out.VisibleCount > 1) {
		t.Fatalf("truncated = %v with visible_count %d", out.Truncated, out.VisibleCount)
	}

	_, rpcErr := NewReadQueryHandlers().Query(context.Background(), json.RawMessage(`{"operation":"scheduled_tasks","limit":1001}`))
	if rpcErr == nil || rpcErr.Code != "invalid_request" || rpcErr.Message != "limit must be between 1 and 1000" {
		t.Fatalf("limit 1001 error = %+v", rpcErr)
	}
}
