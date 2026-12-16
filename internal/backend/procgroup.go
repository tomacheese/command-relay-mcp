package backend

import "strings"

// parseStatGroup extracts the process-group ID and whether the process is a
// zombie from one /proc/<pid>/stat line. The comm field may contain spaces
// and parentheses, so the fields are read after the last ')'.
func parseStatGroup(line string) (pgrp int, zombie bool, ok bool) {
	end := strings.LastIndexByte(line, ')')
	if end < 0 {
		return 0, false, false
	}
	fields := strings.Fields(line[end+1:])
	// state ppid pgrp ...
	if len(fields) < 3 {
		return 0, false, false
	}
	n := 0
	for _, c := range fields[2] {
		if c < '0' || c > '9' {
			return 0, false, false
		}
		n = n*10 + int(c-'0')
	}
	return n, fields[0] == "Z", true
}
