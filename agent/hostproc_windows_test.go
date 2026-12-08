package agent

import (
	"context"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func listForTest(t *testing.T, name string, limit int) HostProcessesResult {
	t.Helper()
	res, rpcErr := listHostProcesses(context.Background(), name, limit)
	if rpcErr != nil {
		t.Fatalf("listHostProcesses: %v", rpcErr)
	}
	return res
}

func findPID(res HostProcessesResult, pid int) (HostProcess, bool) {
	for _, p := range res.Processes {
		if p.PID == pid {
			return p, true
		}
	}
	return HostProcess{}, false
}

func TestHostProcessesListsOwnProcessWithDetails(t *testing.T) {
	res := listForTest(t, "agent.test", 500)
	self, ok := findPID(res, os.Getpid())
	if !ok {
		t.Fatalf("own pid %d not listed in %+v", os.Getpid(), res)
	}
	if self.Threads <= 0 || self.WorkingSetBytes == 0 || self.StartedAt == "" || self.ParentPID == 0 {
		t.Errorf("basic fields: %+v", self)
	}
	if !strings.HasSuffix(strings.ToLower(self.Path), ".exe") {
		t.Errorf("path = %q", self.Path)
	}
	if self.Owner == "" {
		t.Error("owner is empty")
	}
	if !strings.Contains(strings.ToLower(self.CommandLine), "agent.test") {
		t.Errorf("command_line = %q", self.CommandLine)
	}
}

func TestHostProcessesListsSystemProcess(t *testing.T) {
	sys, ok := findPID(listForTest(t, "", 500), 4)
	if !ok || sys.Name != "System" {
		t.Fatalf("pid 4 = %+v, ok=%v", sys, ok)
	}
}

func TestHostProcessesLimit(t *testing.T) {
	res := listForTest(t, "", 1)
	if len(res.Processes) != 1 || !res.Truncated || res.TotalMatched < 2 {
		t.Errorf("limit 1: %+v", res)
	}
}

func TestSystemProcessInformationLayoutMatchesXSys(t *testing.T) {
	var s windows.SYSTEM_PROCESS_INFORMATION
	for name, pair := range map[string][2]uintptr{
		"NumberOfThreads":  {unsafe.Offsetof(s.NumberOfThreads), spiNumberOfThreads},
		"CreateTime":       {unsafe.Offsetof(s.CreateTime), spiCreateTime},
		"UserTime":         {unsafe.Offsetof(s.UserTime), spiUserTime},
		"KernelTime":       {unsafe.Offsetof(s.KernelTime), spiKernelTime},
		"ImageName":        {unsafe.Offsetof(s.ImageName), spiImageNameLength},
		"ImageName.Buffer": {unsafe.Offsetof(s.ImageName) + unsafe.Offsetof(s.ImageName.Buffer), spiImageNameBuffer},
		"UniqueProcessID":  {unsafe.Offsetof(s.UniqueProcessID), spiUniqueProcessID},
		"ParentProcessID":  {unsafe.Offsetof(s.InheritedFromUniqueProcessID), spiParentProcessID},
		"WorkingSetSize":   {unsafe.Offsetof(s.WorkingSetSize), spiWorkingSetSize},
		"PrivatePageCount": {unsafe.Offsetof(s.PrivatePageCount), spiPrivatePageCnt},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: x/sys offset %d, parser offset %d", name, pair[0], pair[1])
		}
	}
	if unsafe.Sizeof(s) < spiMinEntrySize {
		t.Errorf("x/sys struct size %d < parser minimum %d", unsafe.Sizeof(s), spiMinEntrySize)
	}
}

func TestNTPathToDOS(t *testing.T) {
	drives := []dosDevice{{device: `\Device\HarddiskVolume3`, drive: "C:"}, {device: `\Device\HarddiskVolume30`, drive: "D:"}}
	for in, want := range map[string]string{
		`\Device\HarddiskVolume3\Windows\x.exe`: `C:\Windows\x.exe`,
		`\Device\harddiskvolume30\a.exe`:        `D:\a.exe`,
		`\Device\HarddiskVolume3`:               "",
		`\Device\HarddiskVolume9\a.exe`:         "",
	} {
		if got := ntPathToDOS(in, drives); got != want {
			t.Errorf("ntPathToDOS(%q) = %q, want %q", in, got, want)
		}
	}
}
