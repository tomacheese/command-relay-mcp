//go:build linux

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// userHZ is the tick rate of the times in /proc/<pid>/stat; Go has no cgo-free
// sysconf(_SC_CLK_TCK) and it is 100 on every Linux the Agent supports.
const userHZ = 100

func platformProcesses(ctx context.Context) ([]snapshotProcess, error) {
	return collectLinuxProcesses(ctx, "/proc")
}

// collectLinuxProcesses reads every numeric directory under procRoot. A
// process that exits while being read is skipped; one that cannot be read
// keeps what could be read.
func collectLinuxProcesses(ctx context.Context, procRoot string) ([]snapshotProcess, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", procRoot, err)
	}
	var uptime uint64
	if data, err := os.ReadFile(filepath.Join(procRoot, "uptime")); err == nil {
		uptime, _ = parseUptime(string(data))
	}
	users := map[uint32]string{}
	var out []snapshotProcess
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if p, ok := readLinuxProcess(filepath.Join(procRoot, e.Name()), pid, uptime, users); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func vanished(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func readLinuxProcess(dir string, pid int, uptime uint64, users map[uint32]string) (snapshotProcess, bool) {
	p := snapshotProcess{PID: pid}

	statData, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		if vanished(err) {
			return snapshotProcess{}, false
		}
	} else if st, err := parseProcStat(string(statData)); err == nil {
		p.Name, p.PPID = st.Comm, st.PPID
		cpu := float64(st.UTime+st.STime) / userHZ
		p.CPUSeconds = &cpu
		if started := st.StartTime / userHZ; uptime >= started {
			elapsed := uptime - started
			p.ElapsedSeconds = &elapsed
		} else {
			var elapsed uint64
			p.ElapsedSeconds = &elapsed
		}
	}

	var resident *uint64
	if data, err := os.ReadFile(filepath.Join(dir, "statm")); err == nil {
		if pages, err := parseStatm(string(data)); err == nil {
			bytes := pages * uint64(os.Getpagesize())
			resident = &bytes
		}
	}

	cmd, err := readCmdline(filepath.Join(dir, "cmdline"))
	switch {
	case err == nil:
		p.Command = cmd
	case vanished(err):
		return snapshotProcess{}, false
	default:
		p.Unreadable = true
	}

	// A kernel thread or zombie has no command line and no resident memory.
	if resident != nil && (*resident > 0 || p.Command != "") {
		p.RSSBytes = resident
	}

	if info, err := os.Stat(dir); err == nil {
		if sys, ok := info.Sys().(*syscall.Stat_t); ok {
			p.User = lookupUser(sys.Uid, users)
		}
	}
	return p, true
}

func readCmdline(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, processCommandScanBytes))
	if err != nil {
		return "", err
	}
	return joinCmdline(data), nil
}

func lookupUser(uid uint32, cache map[uint32]string) string {
	if name, ok := cache[uid]; ok {
		return name
	}
	name := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(name); err == nil {
		name = u.Username
	}
	cache[uid] = name
	return name
}
