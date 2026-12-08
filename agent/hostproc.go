package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

// splitMultiString splits a double-NUL-terminated UTF-16 multi-string such as
// the GetLogicalDriveStrings result. The input must already exclude the final terminator.
func splitMultiString(buf []uint16) []string {
	var out []string
	start := 0
	for i := 0; i <= len(buf); i++ {
		if i == len(buf) || buf[i] == 0 {
			if i > start {
				out = append(out, string(utf16.Decode(buf[start:i])))
			}
			start = i + 1
		}
	}
	return out
}

// HostProcessesParams is the payload of host.processes.
type HostProcessesParams struct {
	// Name is a case-insensitive substring of the image name.
	Name string `json:"name,omitempty"`
	// Limit is 1..HostProcessesMaxLimit; 0 means HostProcessesDefaultLimit.
	Limit int `json:"limit,omitempty"`
}

// HostProcess is one process of the whole host. Path, Owner and CommandLine
// are set only when the Agent could obtain them.
type HostProcess struct {
	PID             int    `json:"pid"`
	ParentPID       int    `json:"parent_pid"`
	Name            string `json:"name"`
	Threads         int    `json:"threads"`
	WorkingSetBytes uint64 `json:"working_set_bytes"`
	PrivateBytes    uint64 `json:"private_bytes"`
	CPUUserMs       int64  `json:"cpu_user_ms"`
	CPUKernelMs     int64  `json:"cpu_kernel_ms"`
	// StartedAt is an RFC 3339 UTC time, omitted when the OS reports none.
	StartedAt            string `json:"started_at,omitempty"`
	Path                 string `json:"path,omitempty"`
	Owner                string `json:"owner,omitempty"`
	CommandLine          string `json:"command_line,omitempty"`
	CommandLineTruncated bool   `json:"command_line_truncated,omitempty"`
}

// HostProcessesResult is the result of host.processes.
type HostProcessesResult struct {
	Processes    []HostProcess `json:"processes"`
	TotalMatched int           `json:"total_matched"`
	Truncated    bool          `json:"truncated,omitempty"`
}

// HostProcessHandlers implements host.processes.
type HostProcessHandlers struct{}

func NewHostProcessHandlers() *HostProcessHandlers { return &HostProcessHandlers{} }

// List implements host.processes. Parameters are validated on every
// platform before the platform check so the rules are testable everywhere.
func (h *HostProcessHandlers) List(ctx context.Context, raw json.RawMessage) (any, *proto.RPCError) {
	var p HostProcessesParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: "invalid params: " + err.Error()}
		}
	}
	limit, rpcErr := validateHostProcessesParams(p)
	if rpcErr != nil {
		return nil, rpcErr
	}
	result, rpcErr := listHostProcesses(ctx, p.Name, limit)
	if rpcErr != nil {
		return nil, rpcErr
	}
	return result, nil
}

func validateHostProcessesParams(p HostProcessesParams) (int, *proto.RPCError) {
	if p.Limit < 0 || p.Limit > proto.HostProcessesMaxLimit {
		return 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("limit must be between 1 and %d", proto.HostProcessesMaxLimit)}
	}
	if len(p.Name) > proto.HostProcessNameMaxBytes {
		return 0, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: fmt.Sprintf("name must be at most %d bytes", proto.HostProcessNameMaxBytes)}
	}
	if p.Limit == 0 {
		return proto.HostProcessesDefaultLimit, nil
	}
	return p.Limit, nil
}

// selectHostProcesses filters by name, orders by PID and cuts to limit.
func selectHostProcesses(all []HostProcess, name string, limit int) HostProcessesResult {
	needle := strings.ToLower(name)
	matched := make([]HostProcess, 0, len(all))
	for _, p := range all {
		if needle == "" || strings.Contains(strings.ToLower(p.Name), needle) {
			matched = append(matched, p)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool { return matched[i].PID < matched[j].PID })
	res := HostProcessesResult{TotalMatched: len(matched), Processes: matched}
	if len(matched) > limit {
		res.Processes = matched[:limit]
		res.Truncated = true
	}
	return res
}

// truncateCommandLine cuts s to HostProcessCommandLineMaxBytes without
// splitting a rune and reports whether it cut anything.
func truncateCommandLine(s string) (string, bool) {
	max := proto.HostProcessCommandLineMaxBytes
	if len(s) <= max {
		return s, false
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max], true
}

// limitPath drops a path over HostProcessPathMaxBytes instead of cutting it,
// because a cut path would name a different file.
func limitPath(s string) string {
	if len(s) > proto.HostProcessPathMaxBytes {
		return ""
	}
	return s
}

// SYSTEM_PROCESS_INFORMATION field offsets on 64-bit Windows (amd64 and
// arm64 share the layout). The struct is only partly documented, so the
// offsets are fixed here and checked against x/sys on Windows in tests.
const (
	spiNextEntryOffset = 0
	spiNumberOfThreads = 4
	spiCreateTime      = 32
	spiUserTime        = 40
	spiKernelTime      = 48
	spiImageNameLength = 56
	spiImageNameBuffer = 64
	spiUniqueProcessID = 80
	spiParentProcessID = 88
	spiWorkingSetSize  = 144
	spiPrivatePageCnt  = 200
	spiMinEntrySize    = 208
)

// filetimeUnixOffset is 1601-01-01 to 1970-01-01 in 100 ns units.
const filetimeUnixOffset = 116444736000000000

type rawProcess struct {
	pid, ppid, threads       uint64
	createTime, user, kernel int64
	workingSet, privateBytes uint64
	name                     string
}

func (r rawProcess) toHostProcess() HostProcess {
	p := HostProcess{
		PID: int(r.pid), ParentPID: int(r.ppid), Name: r.name, Threads: int(r.threads),
		WorkingSetBytes: r.workingSet, PrivateBytes: r.privateBytes,
		CPUUserMs: r.user / 10_000, CPUKernelMs: r.kernel / 10_000,
	}
	if p.Name == "" && p.PID == 0 {
		p.Name = "System Idle Process"
	}
	if r.createTime > 0 {
		p.StartedAt = time.Unix(0, (r.createTime-filetimeUnixOffset)*100).UTC().Format(time.RFC3339)
	}
	return p
}

var errMalformedSnapshot = errors.New("malformed process snapshot")

// parseSystemProcessInfo walks the SYSTEM_PROCESS_INFORMATION chain in buf.
// base is the address of buf[0]: each image name is an absolute pointer into
// the same buffer.
func parseSystemProcessInfo(buf []byte, base uint64) ([]rawProcess, error) {
	var out []rawProcess
	le := binary.LittleEndian
	off := 0
	for {
		if off < 0 || len(buf)-off < spiMinEntrySize {
			return nil, fmt.Errorf("%w: entry at offset %d does not fit in %d bytes", errMalformedSnapshot, off, len(buf))
		}
		e := buf[off:]
		r := rawProcess{
			threads:      uint64(le.Uint32(e[spiNumberOfThreads:])),
			createTime:   int64(le.Uint64(e[spiCreateTime:])),
			user:         int64(le.Uint64(e[spiUserTime:])),
			kernel:       int64(le.Uint64(e[spiKernelTime:])),
			pid:          le.Uint64(e[spiUniqueProcessID:]),
			ppid:         le.Uint64(e[spiParentProcessID:]),
			workingSet:   le.Uint64(e[spiWorkingSetSize:]),
			privateBytes: le.Uint64(e[spiPrivatePageCnt:]),
		}
		nameLen := int(le.Uint16(e[spiImageNameLength:]))
		if nameLen > 0 {
			ptr := le.Uint64(e[spiImageNameBuffer:])
			start := ptr - base
			if ptr < base || start > uint64(len(buf)) || uint64(len(buf))-start < uint64(nameLen) {
				return nil, fmt.Errorf("%w: image name of entry at offset %d points outside the buffer", errMalformedSnapshot, off)
			}
			u16 := make([]uint16, nameLen/2)
			for i := range u16 {
				u16[i] = le.Uint16(buf[int(start)+2*i:])
			}
			r.name = string(utf16.Decode(u16))
		}
		out = append(out, r)
		next := le.Uint32(e[spiNextEntryOffset:])
		if next == 0 {
			return out, nil
		}
		off += int(next)
	}
}
