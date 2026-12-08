package agent

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

const (
	processSnapshotDefaultLimit = 100
	processSnapshotMaxLimit     = 1000
	processCommandMaxBytes      = 512
	processFilterMaxBytes       = 256
	// processCommandScanBytes caps how much of one command line a collector
	// reads, which is also the window the filter can match in.
	processCommandScanBytes = 32 << 10
)

const (
	processSortPID     = "pid"
	processSortCPU     = "cpu"
	processSortMemory  = "memory"
	processSortElapsed = "elapsed"
)

// snapshotProcess is what a platform collector reports. Command holds at most
// processCommandScanBytes of the full command line.
type snapshotProcess struct {
	PID, PPID      int
	Name, User     string
	Command        string
	Unreadable     bool
	CPUSeconds     *float64
	RSSBytes       *uint64
	ElapsedSeconds *uint64
}

// validateSnapshotParams returns the effective limit.
func validateSnapshotParams(p proto.ProcessSnapshotParams) (int, *proto.RPCError) {
	invalid := func(format string, args ...any) (int, *proto.RPCError) {
		return 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf(format, args...)}
	}
	switch p.Sort {
	case "", processSortPID, processSortCPU, processSortMemory, processSortElapsed:
	default:
		return invalid("sort %q is not one of pid, cpu, memory, elapsed", p.Sort)
	}
	if len(p.Filter) > processFilterMaxBytes {
		return invalid("filter is %d bytes, the maximum is %d", len(p.Filter), processFilterMaxBytes)
	}
	if p.Limit < 0 || p.Limit > processSnapshotMaxLimit {
		return invalid("limit %d is outside 1 to %d", p.Limit, processSnapshotMaxLimit)
	}
	if p.Limit == 0 {
		return processSnapshotDefaultLimit, nil
	}
	return p.Limit, nil
}

// truncateCommand cuts s to at most max bytes without splitting a UTF-8
// sequence.
func truncateCommand(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// sortKey returns the value a process is ordered by and whether it has one.
func sortKey(info proto.ProcessInfo, by string) (float64, bool) {
	switch by {
	case processSortCPU:
		if info.CPUPercent != nil {
			return *info.CPUPercent, true
		}
	case processSortMemory:
		if info.RSSBytes != nil {
			return float64(*info.RSSBytes), true
		}
	case processSortElapsed:
		if info.ElapsedSeconds != nil {
			return float64(*info.ElapsedSeconds), true
		}
	}
	return 0, false
}

// buildProcessSnapshot filters, sorts and bounds raw. limit must come from
// validateSnapshotParams.
func buildProcessSnapshot(raw []snapshotProcess, p proto.ProcessSnapshotParams, limit int) proto.ProcessSnapshotResult {
	res := proto.ProcessSnapshotResult{Processes: []proto.ProcessInfo{}}
	needle := strings.ToLower(p.Filter)
	var matched []proto.ProcessInfo
	for _, r := range raw {
		if r.Unreadable {
			res.UnreadableCount++
		}
		if needle != "" {
			hay := r.Command
			if hay == "" {
				hay = r.Name
			}
			if !strings.Contains(strings.ToLower(hay), needle) {
				continue
			}
		}
		command, cut := truncateCommand(r.Command, processCommandMaxBytes)
		info := proto.ProcessInfo{
			PID: r.PID, PPID: r.PPID, Name: r.Name, User: r.User,
			Command: command, CommandTruncated: cut,
			CPUSeconds: r.CPUSeconds, RSSBytes: r.RSSBytes, ElapsedSeconds: r.ElapsedSeconds,
		}
		if r.CPUSeconds != nil && r.ElapsedSeconds != nil {
			percent := 0.0
			if *r.ElapsedSeconds > 0 {
				percent = *r.CPUSeconds / float64(*r.ElapsedSeconds) * 100
			}
			info.CPUPercent = &percent
		}
		matched = append(matched, info)
	}
	res.MatchedCount = len(matched)

	sort.SliceStable(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		if p.Sort != "" && p.Sort != processSortPID {
			ka, okA := sortKey(a, p.Sort)
			kb, okB := sortKey(b, p.Sort)
			if okA != okB {
				return okA
			}
			if okA && ka != kb {
				return ka > kb
			}
		}
		return a.PID < b.PID
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}
	if matched != nil {
		res.Processes = matched
	}
	res.Truncated = res.MatchedCount > len(res.Processes)
	return res
}
