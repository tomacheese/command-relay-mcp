package agent

import (
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

func f64(v float64) *float64 { return &v }
func u64(v uint64) *uint64   { return &v }

func pids(res proto.ProcessSnapshotResult) []int {
	out := []int{}
	for _, p := range res.Processes {
		out = append(out, p.PID)
	}
	return out
}

func sampleProcesses() []snapshotProcess {
	return []snapshotProcess{
		{PID: 10, Name: "a", Command: "/bin/a --one", CPUSeconds: f64(10), RSSBytes: u64(300), ElapsedSeconds: u64(100)},
		{PID: 20, Name: "b", Command: "/bin/B --two", CPUSeconds: f64(50), RSSBytes: u64(100), ElapsedSeconds: u64(100)},
		{PID: 30, Name: "c", Command: "/bin/c", CPUSeconds: f64(50), RSSBytes: u64(300), ElapsedSeconds: u64(500)},
		{PID: 5, Name: "kthread", Unreadable: false},
		{PID: 40, Name: "d", Command: "", Unreadable: true, ElapsedSeconds: u64(900)},
	}
}

func TestBuildSnapshotSorts(t *testing.T) {
	tests := []struct {
		sort string
		want []int
	}{
		{"", []int{5, 10, 20, 30, 40}},
		{"pid", []int{5, 10, 20, 30, 40}},
		// cpu_percent: 10 -> 10, 20 -> 50, 30 -> 10; 5 and 40 have none and come last by pid.
		{"cpu", []int{20, 10, 30, 5, 40}},
		// rss: 10 and 30 tie at 300 and order by pid; 5 and 40 have none.
		{"memory", []int{10, 30, 20, 5, 40}},
		{"elapsed", []int{40, 30, 10, 20, 5}},
	}
	for _, tt := range tests {
		t.Run("sort="+tt.sort, func(t *testing.T) {
			p := proto.ProcessSnapshotParams{Sort: tt.sort}
			limit, rpcErr := validateSnapshotParams(p)
			if rpcErr != nil {
				t.Fatalf("validate: %+v", rpcErr)
			}
			got := pids(buildProcessSnapshot(sampleProcesses(), p, limit))
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("order = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildSnapshotCPUPercent(t *testing.T) {
	res := buildProcessSnapshot([]snapshotProcess{
		{PID: 1, CPUSeconds: f64(30), ElapsedSeconds: u64(60)},
		{PID: 2, CPUSeconds: f64(3), ElapsedSeconds: u64(0)},
		{PID: 3, CPUSeconds: f64(3)},
	}, proto.ProcessSnapshotParams{}, 100)
	if p := res.Processes[0].CPUPercent; p == nil || *p != 50 {
		t.Errorf("pid 1 cpu_percent = %v, want 50", p)
	}
	if p := res.Processes[1].CPUPercent; p == nil || *p != 0 {
		t.Errorf("pid 2 cpu_percent = %v, want 0 for zero elapsed", p)
	}
	if p := res.Processes[2].CPUPercent; p != nil {
		t.Errorf("pid 3 cpu_percent = %v, want omitted without elapsed", *p)
	}
}

func TestBuildSnapshotLimitAndTruncated(t *testing.T) {
	p := proto.ProcessSnapshotParams{Limit: 2}
	res := buildProcessSnapshot(sampleProcesses(), p, 2)
	if got, want := pids(res), []int{5, 10}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pids = %v, want %v", got, want)
	}
	if res.MatchedCount != 5 || !res.Truncated {
		t.Errorf("matched=%d truncated=%v, want 5 and true", res.MatchedCount, res.Truncated)
	}
	all := buildProcessSnapshot(sampleProcesses(), proto.ProcessSnapshotParams{}, 100)
	if all.MatchedCount != 5 || all.Truncated || len(all.Processes) != 5 {
		t.Errorf("unbounded: matched=%d truncated=%v len=%d", all.MatchedCount, all.Truncated, len(all.Processes))
	}
}

func TestBuildSnapshotFilter(t *testing.T) {
	res := buildProcessSnapshot(sampleProcesses(), proto.ProcessSnapshotParams{Filter: "--TWO"}, 100)
	if got, want := pids(res), []int{20}; !reflect.DeepEqual(got, want) {
		t.Fatalf("case-insensitive filter pids = %v, want %v", got, want)
	}
	byName := buildProcessSnapshot(sampleProcesses(), proto.ProcessSnapshotParams{Filter: "KTHREAD"}, 100)
	if got, want := pids(byName), []int{5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("name fallback pids = %v, want %v", got, want)
	}
	none := buildProcessSnapshot(sampleProcesses(), proto.ProcessSnapshotParams{Filter: "no-such"}, 100)
	if none.MatchedCount != 0 || none.Truncated || none.Processes == nil || len(none.Processes) != 0 {
		t.Errorf("non-matching filter = %+v, want an empty non-nil list", none)
	}
	if none.UnreadableCount != 1 {
		t.Errorf("unreadable_count = %d, want 1 regardless of the filter", none.UnreadableCount)
	}
}

func TestBuildSnapshotTruncatesCommandButFiltersFullLine(t *testing.T) {
	long := strings.Repeat("x", 600) + " tail-marker"
	res := buildProcessSnapshot([]snapshotProcess{{PID: 1, Name: "n", Command: long}}, proto.ProcessSnapshotParams{Filter: "tail-marker"}, 100)
	if len(res.Processes) != 1 {
		t.Fatalf("filter beyond byte 512 did not match: %+v", res)
	}
	got := res.Processes[0]
	if got.Command != strings.Repeat("x", 512) || !got.CommandTruncated {
		t.Errorf("command = %d bytes truncated=%v, want 512 bytes and true", len(got.Command), got.CommandTruncated)
	}
}

func TestTruncateCommand(t *testing.T) {
	tests := []struct {
		name, in string
		max      int
		want     string
		cut      bool
	}{
		{"short", "abc", 5, "abc", false},
		{"exact", "abcde", 5, "abcde", false},
		{"ascii cut", "abcdef", 5, "abcde", true},
		// "あ" is 3 bytes; a cut at byte 4 lands inside the second character.
		{"multibyte boundary", "ああい", 4, "あ", true},
		{"multibyte exact", "ああ", 6, "ああ", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := truncateCommand(tt.in, tt.max)
			if got != tt.want || cut != tt.cut {
				t.Fatalf("truncateCommand(%q, %d) = %q, %v; want %q, %v", tt.in, tt.max, got, cut, tt.want, tt.cut)
			}
		})
	}
}

func TestValidateSnapshotParams(t *testing.T) {
	tests := []struct {
		name    string
		p       proto.ProcessSnapshotParams
		limit   int
		wantMsg string
	}{
		{"defaults", proto.ProcessSnapshotParams{}, 100, ""},
		{"explicit limit", proto.ProcessSnapshotParams{Limit: 1000, Sort: "memory"}, 1000, ""},
		{"bad sort", proto.ProcessSnapshotParams{Sort: "bogus"}, 0, `sort "bogus" is not one of pid, cpu, memory, elapsed`},
		{"limit too big", proto.ProcessSnapshotParams{Limit: 1001}, 0, "limit 1001 is outside 1 to 1000"},
		{"negative limit", proto.ProcessSnapshotParams{Limit: -1}, 0, "limit -1 is outside 1 to 1000"},
		{"filter too long", proto.ProcessSnapshotParams{Filter: strings.Repeat("a", 257)}, 0, "filter is 257 bytes, the maximum is 256"},
		{"filter at limit", proto.ProcessSnapshotParams{Filter: strings.Repeat("a", 256)}, 100, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			limit, rpcErr := validateSnapshotParams(tt.p)
			if tt.wantMsg == "" {
				if rpcErr != nil || limit != tt.limit {
					t.Fatalf("got limit=%d err=%+v, want limit=%d", limit, rpcErr, tt.limit)
				}
				return
			}
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest || rpcErr.Message != tt.wantMsg {
				t.Fatalf("err = %+v, want %s %q", rpcErr, proto.ErrInvalidRequest, tt.wantMsg)
			}
		})
	}
}
