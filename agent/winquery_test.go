package agent

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

func TestSCMQueryError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode string
		wantMsg  string
	}{
		{"access denied", syscall.Errno(5), proto.ErrPermissionDenied, "denied"},
		{"wrapped access denied", fmt.Errorf("open: %w", syscall.Errno(5)), proto.ErrPermissionDenied, "denied"},
		{"other errno", syscall.Errno(1722), proto.ErrInternal, "other"},
		{"plain error", errors.New("x"), proto.ErrInternal, "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := scmQueryError(tt.err, "denied", "other")
			if got.Code != tt.wantCode || got.Message != tt.wantMsg {
				t.Fatalf("scmQueryError = %+v, want code %q message %q", got, tt.wantCode, tt.wantMsg)
			}
		})
	}
}

func TestFormatServiceShow(t *testing.T) {
	got := formatServiceShow(serviceInfo{Name: "Spooler", Description: "Print Spooler", State: serviceRunning, PID: 4242, ExitCode: 0})
	want := "Id=Spooler\nDescription=Print Spooler\nLoadState=loaded\nActiveState=active\nSubState=running\nMainPID=4242\nExecMainStatus=0\n"
	if got != want {
		t.Fatalf("formatServiceShow = %q, want %q", got, want)
	}
}

func TestFormatServiceNotFound(t *testing.T) {
	got := formatServiceNotFound("nope")
	want := "Id=nope\nDescription=\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\nExecMainStatus=0\n"
	if got != want {
		t.Fatalf("formatServiceNotFound = %q, want %q", got, want)
	}
}

func TestFormatServiceUnitLine_States(t *testing.T) {
	cases := map[uint32]string{
		serviceStopped:         "svc loaded inactive dead desc\n",
		serviceStartPending:    "svc loaded activating start desc\n",
		serviceStopPending:     "svc loaded deactivating stop desc\n",
		serviceRunning:         "svc loaded active running desc\n",
		serviceContinuePending: "svc loaded activating continue desc\n",
		servicePausePending:    "svc loaded deactivating pause desc\n",
		servicePaused:          "svc loaded active paused desc\n",
		99:                     "svc loaded unknown state-99 desc\n",
	}
	for state, want := range cases {
		if got := formatServiceUnitLine(serviceInfo{Name: "svc", Description: "desc", State: state}); got != want {
			t.Errorf("state %d: got %q, want %q", state, got, want)
		}
	}
}

func TestJournalXPath(t *testing.T) {
	since := time.Date(2026, 11, 29, 11, 30, 5, 0, time.UTC)
	got := journalXPath(since, "", "Spooler", "Print Spooler")
	want := "*[System[TimeCreated[@SystemTime>='2026-11-29T11:30:05.000Z']] and (System[Provider[@Name='Spooler']] or EventData[Data='Spooler'] or System[Provider[@Name='Print Spooler']] or EventData[Data='Print Spooler'])]"
	if got != want {
		t.Fatalf("journalXPath = %s, want %s", got, want)
	}
}

func TestJournalXPath_SkipsNamesWithQuotes(t *testing.T) {
	since := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	got := journalXPath(since, "", "Spooler", "it's", "")
	want := "*[System[TimeCreated[@SystemTime>='2026-11-29T00:00:00.000Z']] and (System[Provider[@Name='Spooler']] or EventData[Data='Spooler'])]"
	if got != want {
		t.Fatalf("journalXPath = %s, want %s", got, want)
	}
}

func TestJournalXPath_LevelClauseAndNoNames(t *testing.T) {
	since := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		level string
		names []string
		want  string
	}{
		{"level only", "Level>=1 and Level<=2", nil, "*[System[TimeCreated[@SystemTime>='2026-11-29T00:00:00.000Z']] and System[Level>=1 and Level<=2]]"},
		{"level and name", "Level<=4", []string{"Spooler"}, "*[System[TimeCreated[@SystemTime>='2026-11-29T00:00:00.000Z']] and System[Level<=4] and (System[Provider[@Name='Spooler']] or EventData[Data='Spooler'])]"},
		{"nothing else", "", []string{""}, "*[System[TimeCreated[@SystemTime>='2026-11-29T00:00:00.000Z']]]"},
	}
	for _, tc := range cases {
		if got := journalXPath(since, tc.level, tc.names...); got != tc.want {
			t.Errorf("%s: journalXPath = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// Events captured from a Windows Server 2022 machine through EvtRender.
const (
	serviceStateEventXML = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Service Control Manager' Guid='{555908d1-a6d7-4695-8e1e-26931d2012f4}' EventSourceName='Service Control Manager'/><EventID Qualifiers='16384'>7036</EventID><Version>0</Version><Level>4</Level><Task>0</Task><Opcode>0</Opcode><Keywords>0x8080000000000000</Keywords><TimeCreated SystemTime='2026-11-29T14:08:51.4003369Z'/><EventRecordID>446</EventRecordID><Correlation/><Execution ProcessID='684' ThreadID='2776'/><Channel>System</Channel><Computer>TESTHOST</Computer><Security/></System><EventData><Data Name='param1'>Command Relay Agent</Data><Data Name='param2'>実行中</Data><Binary>63006F006D006D0061006E0064002D00720065006C00610079002D006100670065006E0074002F0034000000</Binary></EventData></Event>`
	serviceCrashEventXML = `<Event xmlns='http://schemas.microsoft.com/win/2004/08/events/event'><System><Provider Name='Service Control Manager' Guid='{555908d1-a6d7-4695-8e1e-26931d2012f4}' EventSourceName='Service Control Manager'/><EventID Qualifiers='49152'>7031</EventID><Version>0</Version><Level>2</Level><Task>0</Task><Opcode>0</Opcode><Keywords>0x8080000000000000</Keywords><TimeCreated SystemTime='2026-11-29T14:08:46.3885976Z'/><EventRecordID>445</EventRecordID><Correlation/><Execution ProcessID='684' ThreadID='2776'/><Channel>System</Channel><Computer>TESTHOST</Computer><Security/></System><EventData><Data Name='param1'>Command Relay Agent</Data><Data Name='param2'>1</Data><Data>unnamed</Data></EventData></Event>`
)

func TestFormatEventXML(t *testing.T) {
	event, err := formatEventXML(serviceStateEventXML)
	if err != nil {
		t.Fatal(err)
	}
	want := "2026-11-29T14:08:51.400Z System Service Control Manager[7036] Information: param1=Command Relay Agent param2=実行中\n"
	if event.Text != want {
		t.Fatalf("text = %q, want %q", event.Text, want)
	}
	if wantAt := time.Date(2026, 11, 29, 14, 8, 51, 400_336_900, time.UTC); !event.At.Equal(wantAt) {
		t.Fatalf("time = %v, want %v", event.At, wantAt)
	}
	if event.RecordID != 446 {
		t.Fatalf("record id = %d, want 446", event.RecordID)
	}
}

func TestFormatEventXML_ErrorLevelAndUnnamedData(t *testing.T) {
	event, err := formatEventXML(serviceCrashEventXML)
	if err != nil {
		t.Fatal(err)
	}
	want := "2026-11-29T14:08:46.388Z System Service Control Manager[7031] Error: param1=Command Relay Agent param2=1 unnamed\n"
	if event.Text != want {
		t.Fatalf("text = %q, want %q", event.Text, want)
	}
}

func TestFormatEventXML_RejectsMalformedInput(t *testing.T) {
	if _, err := formatEventXML("<Event>"); err == nil {
		t.Fatal("expected an error for truncated xml")
	}
	if _, err := formatEventXML("<Event><System><TimeCreated SystemTime='yesterday'/></System></Event>"); err == nil {
		t.Fatal("expected an error for an unparseable time")
	}
}

func TestMergeEvents_NewestFirstAndLimited(t *testing.T) {
	at := func(minute int) time.Time { return time.Date(2026, 11, 29, 10, minute, 0, 0, time.UTC) }
	system := []eventLine{{At: at(5), Text: "sys-5\n"}, {At: at(1), Text: "sys-1\n"}}
	app := []eventLine{{At: at(3), Text: "app-3\n"}, {At: at(9), Text: "app-9\n"}}

	got := joinEvents(mergeEvents(3, system, app))
	want := "app-9\nsys-5\napp-3\n"
	if got != want {
		t.Fatalf("merged = %q, want %q", got, want)
	}
}
