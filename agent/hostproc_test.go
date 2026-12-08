package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"

	"command-relay-mcp/internal/proto"
)

const testEntrySize = 256

type snapshotEntry struct {
	pid, ppid, threads       uint64
	createTime, user, kernel int64
	workingSet, privateBytes uint64
	name                     string
	nameOutsideBuffer        bool
	nextOffsetOverride       *uint32
}

// buildSnapshot lays entries out like SystemProcessInformation: fixed-size
// entries with each image name stored after the entries, referenced by an
// absolute pointer (base + offset).
func buildSnapshot(base uint64, entries []snapshotEntry) []byte {
	namesAt := len(entries) * testEntrySize
	buf := make([]byte, namesAt)
	for i, e := range entries {
		off := i * testEntrySize
		u16 := utf16.Encode([]rune(e.name))
		nameOff := len(buf)
		for _, c := range u16 {
			buf = append(buf, byte(c), byte(c>>8))
		}
		next := uint32(testEntrySize)
		if i == len(entries)-1 {
			next = 0
		}
		if e.nextOffsetOverride != nil {
			next = *e.nextOffsetOverride
		}
		le := binary.LittleEndian
		le.PutUint32(buf[off+0:], next)
		le.PutUint32(buf[off+4:], uint32(e.threads))
		le.PutUint64(buf[off+32:], uint64(e.createTime))
		le.PutUint64(buf[off+40:], uint64(e.user))
		le.PutUint64(buf[off+48:], uint64(e.kernel))
		le.PutUint16(buf[off+56:], uint16(len(u16)*2))
		ptr := base + uint64(nameOff)
		if e.nameOutsideBuffer {
			ptr = base + 1<<30
		}
		le.PutUint64(buf[off+64:], ptr)
		le.PutUint64(buf[off+80:], e.pid)
		le.PutUint64(buf[off+88:], e.ppid)
		le.PutUint64(buf[off+144:], e.workingSet)
		le.PutUint64(buf[off+200:], e.privateBytes)
	}
	return buf
}

func TestParseSystemProcessInfoRoundTrip(t *testing.T) {
	const base = 0x7ff000000000
	// 2024-01-01T00:00:00Z as a FILETIME.
	const ft = 133485408000000000
	buf := buildSnapshot(base, []snapshotEntry{
		{pid: 0, name: ""},
		{pid: 1234, ppid: 4, threads: 7, createTime: ft, user: 25_000, kernel: 12_345_678, workingSet: 4096, privateBytes: 8192, name: "VRChat.exe"},
	})
	got, err := parseSystemProcessInfo(buf, base)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d entries, want 2", len(got))
	}
	idle := got[0].toHostProcess()
	if idle.PID != 0 || idle.Name != "System Idle Process" || idle.StartedAt != "" {
		t.Errorf("idle = %+v", idle)
	}
	p := got[1].toHostProcess()
	want := HostProcess{
		PID: 1234, ParentPID: 4, Name: "VRChat.exe", Threads: 7,
		WorkingSetBytes: 4096, PrivateBytes: 8192, CPUUserMs: 2, CPUKernelMs: 1234,
		StartedAt: "2024-01-01T00:00:00Z",
	}
	if p != want {
		t.Errorf("got %+v, want %+v", p, want)
	}
}

func TestParseSystemProcessInfoRejectsMalformed(t *testing.T) {
	const base = 0x1000
	past := uint32(1 << 20)
	cases := map[string][]byte{
		"truncated entry": make([]byte, 100),
		"name outside":    buildSnapshot(base, []snapshotEntry{{pid: 1, name: "a.exe", nameOutsideBuffer: true}}),
		"next past end":   buildSnapshot(base, []snapshotEntry{{pid: 1, name: "a.exe", nextOffsetOverride: &past}}),
	}
	for name, buf := range cases {
		if _, err := parseSystemProcessInfo(buf, base); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestSelectHostProcesses(t *testing.T) {
	all := []HostProcess{
		{PID: 30, Name: "unity.exe"}, {PID: 10, Name: "vrchat.exe"},
		{PID: 20, Name: "VRServer.exe"}, {PID: 5, Name: "System"},
	}
	got := selectHostProcesses(all, "VR", 10)
	if got.TotalMatched != 2 || got.Truncated || len(got.Processes) != 2 || got.Processes[0].PID != 10 || got.Processes[1].PID != 20 {
		t.Errorf("filter: %+v", got)
	}
	got = selectHostProcesses(all, "", 3)
	if got.TotalMatched != 4 || !got.Truncated || len(got.Processes) != 3 || got.Processes[0].PID != 5 {
		t.Errorf("limit: %+v", got)
	}
	if got := selectHostProcesses(all, "nomatch", 3); got.Processes == nil || len(got.Processes) != 0 {
		t.Errorf("empty result must be a non-nil empty slice: %+v", got)
	}
}

func TestValidateHostProcessesParams(t *testing.T) {
	for _, tc := range []struct {
		limit   int
		want    int
		invalid bool
	}{{0, 100, false}, {1, 1, false}, {500, 500, false}, {-1, 0, true}, {501, 0, true}} {
		got, err := validateHostProcessesParams(HostProcessesParams{Limit: tc.limit})
		if tc.invalid != (err != nil) || (err == nil && got != tc.want) {
			t.Errorf("limit %d: got %d, %v", tc.limit, got, err)
		}
		if err != nil && err.Code != proto.ErrInvalidRequest {
			t.Errorf("limit %d: code %s", tc.limit, err.Code)
		}
	}
	if _, err := validateHostProcessesParams(HostProcessesParams{Name: strings.Repeat("a", 257)}); err == nil {
		t.Error("long name must be rejected")
	}
}

func TestSplitMultiString(t *testing.T) {
	buf := utf16.Encode([]rune("C:\\\x00D:\\\x00E:\\"))
	got := splitMultiString(buf)
	if len(got) != 3 || got[0] != "C:\\" || got[1] != "D:\\" || got[2] != "E:\\" {
		t.Fatalf("splitMultiString = %q", got)
	}
	if got := splitMultiString(nil); len(got) != 0 {
		t.Fatalf("empty input = %q", got)
	}
}

func TestTruncateCommandLine(t *testing.T) {
	if s, cut := truncateCommandLine("short"); s != "short" || cut {
		t.Errorf("short: %q %v", s, cut)
	}
	// 2047 ASCII bytes then a 3-byte rune straddling the 2048 limit.
	in := strings.Repeat("a", 2047) + "あ"
	s, cut := truncateCommandLine(in)
	if !cut || !utf8.ValidString(s) || len(s) != 2047 {
		t.Errorf("multibyte: len=%d cut=%v valid=%v", len(s), cut, utf8.ValidString(s))
	}
}

func TestLimitPath(t *testing.T) {
	if limitPath(strings.Repeat("a", 4096)) == "" || limitPath(strings.Repeat("a", 4097)) != "" {
		t.Error("path limit is 4096 bytes")
	}
}

func TestHostProcessesHandlerValidatesBeforePlatform(t *testing.T) {
	h := NewHostProcessHandlers()
	_, rpcErr := h.List(context.Background(), json.RawMessage(`{"limit":501}`))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
		t.Fatalf("limit 501: %v", rpcErr)
	}
	_, rpcErr = h.List(context.Background(), json.RawMessage(`{`))
	if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
		t.Fatalf("bad json: %v", rpcErr)
	}
	if runtime.GOOS == "windows" {
		return
	}
	_, rpcErr = h.List(context.Background(), json.RawMessage(`{}`))
	if rpcErr == nil || rpcErr.Code != proto.ErrUnsupported {
		t.Fatalf("non-Windows: %v", rpcErr)
	}
}
