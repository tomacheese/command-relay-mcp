package agent

import (
	"context"
	"os"
	"testing"
)

func TestPlatformProcessesListsOwnProcess(t *testing.T) {
	got, err := platformProcesses(context.Background())
	if err != nil {
		t.Fatalf("platformProcesses: %v", err)
	}
	var self *snapshotProcess
	for i := range got {
		if got[i].PID == os.Getpid() {
			self = &got[i]
		}
	}
	if self == nil {
		t.Fatalf("own pid %d not listed among %d processes", os.Getpid(), len(got))
	}
	if self.PPID != os.Getppid() {
		t.Errorf("ppid = %d, want %d", self.PPID, os.Getppid())
	}
	if self.Command == "" || self.User == "" || self.Unreadable {
		t.Errorf("own process = %+v, want a command line, a user and readable", *self)
	}
	if self.RSSBytes == nil || *self.RSSBytes == 0 {
		t.Errorf("rss = %v, want > 0", self.RSSBytes)
	}
	if self.ElapsedSeconds == nil || self.CPUSeconds == nil {
		t.Errorf("elapsed/cpu = %v/%v, want set", self.ElapsedSeconds, self.CPUSeconds)
	}
}

func TestPlatformProcessesCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := platformProcesses(ctx); err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
