package agent

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"command-relay-mcp/internal/proto"
)

// pseudoFilesystems are kernel-internal filesystem types with no storage
// behind them. squashfs is listed because its read-only images are always full.
var pseudoFilesystems = map[string]bool{
	"proc": true, "sysfs": true, "devtmpfs": true, "devpts": true,
	"cgroup": true, "cgroup2": true, "securityfs": true, "debugfs": true,
	"tracefs": true, "pstore": true, "bpf": true, "configfs": true,
	"fusectl": true, "mqueue": true, "hugetlbfs": true, "autofs": true,
	"binfmt_misc": true, "nsfs": true, "efivarfs": true, "selinuxfs": true,
	"squashfs": true,
}

// mountEntry is one mount that may hold data. Device identifies the
// underlying filesystem, so bind mounts of it can be collapsed.
type mountEntry struct {
	Device     string
	MountPoint string
	FSType     string
}

// parseUptime reads /proc/uptime and returns whole seconds.
func parseUptime(data string) (uint64, error) {
	fields := strings.Fields(data)
	if len(fields) == 0 {
		return 0, fmt.Errorf("uptime: empty input")
	}
	seconds, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, fmt.Errorf("uptime: invalid value %q", fields[0])
	}
	return uint64(seconds), nil
}

// parseLoadAvg reads the first three fields of /proc/loadavg.
func parseLoadAvg(data string) (proto.HostLoadAverage, error) {
	fields := strings.Fields(data)
	if len(fields) < 3 {
		return proto.HostLoadAverage{}, fmt.Errorf("loadavg: want at least 3 fields, got %d", len(fields))
	}
	var values [3]float64
	for i := range values {
		v, err := strconv.ParseFloat(fields[i], 64)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return proto.HostLoadAverage{}, fmt.Errorf("loadavg: invalid field %d %q", i+1, fields[i])
		}
		values[i] = v
	}
	return proto.HostLoadAverage{One: values[0], Five: values[1], Fifteen: values[2]}, nil
}

// parseMemInfo reads MemTotal and MemAvailable from /proc/meminfo. Both are
// reported in kB by the kernel; a kernel without MemAvailable (before 3.14)
// is an error because the result has no way to leave one of them out.
func parseMemInfo(data string) (proto.HostMemory, error) {
	var total, available uint64
	var haveTotal, haveAvailable bool
	for _, line := range strings.Split(data, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok || (name != "MemTotal" && name != "MemAvailable") {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 || fields[1] != "kB" {
			return proto.HostMemory{}, fmt.Errorf("meminfo: malformed %s line %q", name, line)
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || kb > math.MaxUint64/1024 {
			return proto.HostMemory{}, fmt.Errorf("meminfo: invalid %s value %q", name, fields[0])
		}
		if name == "MemTotal" {
			total, haveTotal = kb*1024, true
		} else {
			available, haveAvailable = kb*1024, true
		}
	}
	if !haveTotal || !haveAvailable {
		return proto.HostMemory{}, fmt.Errorf("meminfo: MemTotal and MemAvailable are both required (found MemTotal=%t MemAvailable=%t)", haveTotal, haveAvailable)
	}
	return proto.HostMemory{TotalBytes: total, AvailableBytes: available}, nil
}

// parseOSRelease reads NAME and VERSION_ID from /etc/os-release. Either is
// empty when absent (rolling distributions have no VERSION_ID).
func parseOSRelease(data string) (name, versionID string) {
	for _, line := range strings.Split(data, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if n := len(value); n >= 2 && (value[0] == '"' || value[0] == '\'') && value[n-1] == value[0] {
			value = value[1 : n-1]
		}
		switch key {
		case "NAME":
			name = value
		case "VERSION_ID":
			versionID = value
		}
	}
	return name, versionID
}

// parseMountInfo reads /proc/self/mountinfo. The layout is
// "id parent major:minor root mountpoint options [optional...] - fstype source superoptions".
// Pseudo filesystems are dropped. When several mounts share one path only the
// last, the one that is visible, is kept, because statfs on that path
// describes it. Then repeated devices (bind mounts, btrfs subvolumes) keep
// their first mount point. The result is sorted by mount point.
func parseMountInfo(data string) ([]mountEntry, error) {
	var all []mountEntry
	for _, line := range strings.Split(data, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		sep := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+1 >= len(fields) {
			return nil, fmt.Errorf("mountinfo: malformed line %q", line)
		}
		fsType := fields[sep+1]
		if pseudoFilesystems[fsType] {
			continue
		}
		all = append(all, mountEntry{Device: fields[2], MountPoint: unescapeMountField(fields[4]), FSType: fsType})
	}

	lastAtPath := map[string]int{}
	for i, e := range all {
		lastAtPath[e.MountPoint] = i
	}
	var entries []mountEntry
	seenDevice := map[string]bool{}
	for i, e := range all {
		if lastAtPath[e.MountPoint] != i || seenDevice[e.Device] {
			continue
		}
		seenDevice[e.Device] = true
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].MountPoint < entries[j].MountPoint })
	return entries, nil
}

// unescapeMountField decodes the \ooo octal escapes the kernel uses for
// space, tab, newline and backslash in mountinfo paths.
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
