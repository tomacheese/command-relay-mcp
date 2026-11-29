package agent

import (
	"testing"
	"time"
)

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
	got := journalXPath(since, "Spooler", "Print Spooler")
	want := "*[System[TimeCreated[@SystemTime>='2026-11-29T11:30:05.000Z']] and (System[Provider[@Name='Spooler']] or EventData[Data='Spooler'] or System[Provider[@Name='Print Spooler']] or EventData[Data='Print Spooler'])]"
	if got != want {
		t.Fatalf("journalXPath = %s, want %s", got, want)
	}
}

func TestJournalXPath_SkipsNamesWithQuotes(t *testing.T) {
	since := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	got := journalXPath(since, "Spooler", "it's", "")
	want := "*[System[TimeCreated[@SystemTime>='2026-11-29T00:00:00.000Z']] and (System[Provider[@Name='Spooler']] or EventData[Data='Spooler'])]"
	if got != want {
		t.Fatalf("journalXPath = %s, want %s", got, want)
	}
}

const wevtutilSample = `Event[0]:
  Log Name: System
  Source: Service Control Manager
  Date: 2026-11-29T20:50:01.123
  Event ID: 7036
  Description:
The Print Spooler service entered the running state.

Event[1]:
  Log Name: System
  Source: Service Control Manager
  Date: 2026-11-29T20:40:00.000
  Event ID: 7036
  Description:
The Print Spooler service entered the stopped state.

`

func TestParseWevtutilText(t *testing.T) {
	events := parseWevtutilText(wevtutilSample)
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	wantFirst := time.Date(2026, 11, 29, 20, 50, 1, 123_000_000, time.Local)
	if !events[0].At.Equal(wantFirst) {
		t.Fatalf("first event time = %v, want %v", events[0].At, wantFirst)
	}
	if got := joinEvents(events); got != wevtutilSample {
		t.Fatalf("round trip = %q, want %q", got, wevtutilSample)
	}
}

func TestParseWevtutilText_IgnoresPreamble(t *testing.T) {
	if events := parseWevtutilText("no events here\n"); len(events) != 0 {
		t.Fatalf("events = %+v, want none", events)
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
