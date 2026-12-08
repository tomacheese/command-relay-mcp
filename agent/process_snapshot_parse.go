package agent

import (
	"fmt"
	"strconv"
	"strings"
)

// procStat holds the /proc/<pid>/stat fields the snapshot uses.
type procStat struct {
	Comm      string
	PPID      int
	UTime     uint64 // clock ticks
	STime     uint64 // clock ticks
	StartTime uint64 // clock ticks since boot
}

// Field positions after the closing parenthesis of comm, where field 0 is
// the state (proc(5) fields 3 onward).
const (
	statFieldPPID      = 1
	statFieldUTime     = 11
	statFieldSTime     = 12
	statFieldStartTime = 19
)

// parseProcStat reads the comm between the first "(" and the last ")",
// because comm may itself contain spaces and parentheses.
func parseProcStat(data string) (procStat, error) {
	open := strings.IndexByte(data, '(')
	closing := strings.LastIndexByte(data, ')')
	if open < 0 || closing < open {
		return procStat{}, fmt.Errorf("stat has no parenthesised comm: %q", data)
	}
	fields := strings.Fields(data[closing+1:])
	if len(fields) <= statFieldStartTime {
		return procStat{}, fmt.Errorf("stat has %d fields after comm, want more than %d", len(fields), statFieldStartTime)
	}
	st := procStat{Comm: data[open+1 : closing]}
	ppid, err := strconv.Atoi(fields[statFieldPPID])
	if err != nil {
		return procStat{}, fmt.Errorf("stat ppid %q: %w", fields[statFieldPPID], err)
	}
	st.PPID = ppid
	for _, f := range []struct {
		index int
		dst   *uint64
	}{{statFieldUTime, &st.UTime}, {statFieldSTime, &st.STime}, {statFieldStartTime, &st.StartTime}} {
		v, err := strconv.ParseUint(fields[f.index], 10, 64)
		if err != nil {
			return procStat{}, fmt.Errorf("stat field %d %q: %w", f.index+3, fields[f.index], err)
		}
		*f.dst = v
	}
	return st, nil
}

// parseStatm returns the resident set size in pages (second field).
func parseStatm(data string) (uint64, error) {
	fields := strings.Fields(data)
	if len(fields) < 2 {
		return 0, fmt.Errorf("statm has %d fields, want at least 2: %q", len(fields), data)
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("statm resident %q: %w", fields[1], err)
	}
	return pages, nil
}

// joinCmdline turns the NUL separated /proc/<pid>/cmdline into one line.
func joinCmdline(data []byte) string {
	return strings.ReplaceAll(strings.TrimRight(string(data), "\x00"), "\x00", " ")
}
