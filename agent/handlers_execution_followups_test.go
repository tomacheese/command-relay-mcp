//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"unicode/utf8"
)

func waitForLen(t *testing.T, rb *RingBuffer, want int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for rb.Len() < want {
		if time.Now().After(deadline) {
			t.Fatalf("buffer length stayed at %d, want %d", rb.Len(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestProcessRecord_FinishedAtIsZeroWhileRunningAndSetAfterExit(t *testing.T) {
	f := newPollFixture(t, 1024)
	_, rec := f.start(t, "sleep 0.3")
	if got := rec.FinishedAt(); !got.IsZero() {
		t.Fatalf("FinishedAt while running = %v, want zero", got)
	}
	waitExited(t, rec)
	if got := rec.FinishedAt(); got.IsZero() || got.Before(rec.StartedAt) {
		t.Fatalf("FinishedAt after exit = %v, want a time after %v", got, rec.StartedAt)
	}
}

func TestExecutionGet_DerivesEndedAtFromExitedProcessWhileHistoryRowLags(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, "exit 7")
	waitExited(t, rec)

	res := f.get(t, ExecutionGetParams{ExecutionID: execID})
	if res.Execution.EndedAt == nil || !res.Execution.EndedAt.Equal(rec.FinishedAt()) {
		t.Fatalf("ended_at = %v, want %v", res.Execution.EndedAt, rec.FinishedAt())
	}
	if res.Execution.ExitCode == nil || *res.Execution.ExitCode != 7 {
		t.Fatalf("exit_code = %v, want 7", res.Execution.ExitCode)
	}

	stored, err := f.hist.Get(execID)
	if err != nil {
		t.Fatalf("hist.Get: %v", err)
	}
	if stored.EndedAt != nil {
		t.Fatalf("the read path must not write ended_at, stored = %v", stored.EndedAt)
	}

	if err := f.hist.RecordEnd(execID, rec.FinishedAt(), rec.ExitCode()); err != nil {
		t.Fatalf("RecordEnd: %v", err)
	}
	after := f.get(t, ExecutionGetParams{ExecutionID: execID})
	if after.Execution.EndedAt == nil || !after.Execution.EndedAt.Equal(*res.Execution.EndedAt) {
		t.Fatalf("persisted ended_at = %v, want the derived %v", after.Execution.EndedAt, res.Execution.EndedAt)
	}
}

func TestExecutionGet_LeavesEndedAtNullWhileProcessRuns(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, "sleep 5")
	t.Cleanup(func() { f.mgr.TerminateAll(100) })

	res := f.get(t, ExecutionGetParams{ExecutionID: execID})
	if res.Execution.EndedAt != nil || res.Execution.ExitCode != nil {
		t.Fatalf("running execution = %+v, want no ended_at/exit_code", res.Execution)
	}
	_ = rec
}

func TestExecutionGet_OutputCompleteWhenExitedFullyReadWithoutEviction(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, "printf 'hi'")
	waitExited(t, rec)

	partial := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, MaxBytes: 1})
	if partial.Process.OutputComplete || !partial.Process.HasMoreOutput {
		t.Fatalf("partial read = %+v, want has_more_output and not complete", partial.Process)
	}

	full := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	if full.Process.Stdout != "hi" || !full.Process.OutputComplete {
		t.Fatalf("full read = %+v, want stdout hi and output_complete", full.Process)
	}
}

func TestExecutionGet_OutputCompleteStaysFalseAfterAnyEviction(t *testing.T) {
	f := newPollFixture(t, 4)
	execID, rec := f.start(t, "printf 'abcdefgh'")
	waitExited(t, rec)

	first := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	if first.Process.StdoutDroppedBytes != 4 || first.Process.OutputComplete {
		t.Fatalf("first read = %+v, want 4 dropped bytes and not complete", first.Process)
	}

	// A later poll past the evicted region reports no dropped bytes, but the stream still has a gap.
	later := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: first.Process.NextStdoutOffset})
	if later.Process.StdoutDroppedBytes != 0 || later.Process.HasMoreOutput || later.Process.OutputComplete {
		t.Fatalf("later read = %+v, want no dropped bytes, nothing more, and still not complete", later.Process)
	}
}

func TestExecutionGet_OutputIncompleteWhileRunningOrUnavailable(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, _ := f.start(t, "sleep 5")
	t.Cleanup(func() { f.mgr.TerminateAll(100) })

	running := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	if running.Process.State != processStateRunning || running.Process.OutputComplete {
		t.Fatalf("running = %+v, want running and not complete", running.Process)
	}

	if err := f.hist.RecordStart(context.Background(), ExecutionStart{ExecutionID: "orphan", ProcessID: "no-such-process", DeviceID: "pine", Mode: "write", Command: "true", StartedAt: time.Now()}); err != nil {
		t.Fatalf("RecordStart: %v", err)
	}
	gone := f.get(t, ExecutionGetParams{ExecutionID: "orphan", IncludeOutput: true})
	if gone.Process.State != processStateUnavailable || gone.Process.OutputComplete {
		t.Fatalf("unavailable = %+v, want unavailable and not complete", gone.Process)
	}
}

func TestExecutionGet_DoesNotSplitMultiByteCharacterAcrossPolls(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, `printf 'x\xe3\x81'; sleep 1; printf '\x82'`)
	waitForLen(t, rec.Stdout, 3)

	first := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	if first.Process.Stdout != "x" || first.Process.NextStdoutOffset != 1 || !first.Process.HasMoreOutput {
		t.Fatalf("first poll = %+v, want stdout \"x\", next offset 1 and has_more_output", first.Process)
	}

	waitForLen(t, rec.Stdout, 4)
	second := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: first.Process.NextStdoutOffset})
	if second.Process.Stdout != "あ" || second.Process.NextStdoutOffset != 4 {
		t.Fatalf("second poll = %+v, want あ and next offset 4", second.Process)
	}
}

func TestExecutionGet_MaxBytesInsideCharacterStillAdvancesAndNeverCorrupts(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, "printf 'あい'")
	waitExited(t, rec)

	var got string
	var offset int64
	for i := 0; i < 20; i++ {
		res := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true, StdoutOffset: offset, MaxBytes: 4})
		if !utf8.ValidString(res.Process.Stdout) {
			t.Fatalf("poll %d returned invalid UTF-8 %q", i, res.Process.Stdout)
		}
		got += res.Process.Stdout
		offset = res.Process.NextStdoutOffset
		if !res.Process.HasMoreOutput {
			break
		}
	}
	if got != "あい" {
		t.Fatalf("reassembled output = %q, want あい", got)
	}
}

func TestExecutionGet_ExitedProcessDeliversTrailingInvalidBytes(t *testing.T) {
	f := newPollFixture(t, 1024)
	execID, rec := f.start(t, `printf 'a\xe3\x81'`)
	waitExited(t, rec)

	res := f.get(t, ExecutionGetParams{ExecutionID: execID, IncludeOutput: true})
	if res.Process.NextStdoutOffset != 3 || res.Process.HasMoreOutput || !res.Process.OutputComplete {
		t.Fatalf("poll = %+v, want all 3 bytes delivered and complete", res.Process)
	}
}

func TestProcessRead_DoesNotSplitMultiByteCharacterAcrossPolls(t *testing.T) {
	f := newPollFixture(t, 1024)
	_, rec := f.start(t, `printf 'x\xe3\x81'; sleep 1; printf '\x82'`)
	h := NewProcessHandlers(f.mgr, nil, f.hist, "pine")
	waitForLen(t, rec.Stdout, 3)

	read := func(offset int64) ProcessReadResult {
		t.Helper()
		raw, _ := json.Marshal(ProcessReadParams{ProcessID: rec.ID, StdoutOffset: offset})
		res, rpcErr := h.Read(context.Background(), raw)
		if rpcErr != nil {
			t.Fatalf("Read: %+v", rpcErr)
		}
		return res.(ProcessReadResult)
	}

	first := read(0)
	if first.Stdout != "x" || first.NextStdoutOffset != 1 {
		t.Fatalf("first read = %+v, want stdout \"x\" and next offset 1", first)
	}
	waitForLen(t, rec.Stdout, 4)
	second := read(first.NextStdoutOffset)
	if second.Stdout != "あ" || second.NextStdoutOffset != 4 {
		t.Fatalf("second read = %+v, want あ and next offset 4", second)
	}
}
