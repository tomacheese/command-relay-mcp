package backend

import (
	"os"
	"strconv"
)

// countProcessGroup returns how many non-zombie processes are in the process
// group pgid, or -1 when /proc cannot be listed. A process that exits while
// the scan runs is skipped, so the result is a snapshot.
func countProcessGroup(pgid int) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return -1
	}
	n := 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		if pg, zombie, ok := parseStatGroup(string(data)); ok && pg == pgid && !zombie {
			n++
		}
	}
	return n
}
