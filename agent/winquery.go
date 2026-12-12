package agent

import (
	"encoding/xml"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"command-relay-mcp/internal/proto"
)

const (
	scmConnectDeniedMessage   = "the Agent account may not connect to the service control manager (access denied)"
	scmEnumerateDeniedMessage = "the Agent account may not enumerate services (access denied: SC_MANAGER_ENUMERATE_SERVICE is required); use systemd_status for a single service"
)

// scmQueryError reports a denied Service Control Manager right as
// permission_denied, so a limited account sees the cause instead of an
// internal error.
func scmQueryError(err error, deniedMessage, otherMessage string) *proto.RPCError {
	if errors.Is(err, errnoAccessDenied) {
		return &proto.RPCError{Code: proto.ErrPermissionDenied, Message: deniedMessage}
	}
	return internalQueryError(otherMessage)
}

// Windows service states as reported by the Service Control Manager
// (SERVICE_STOPPED and friends). They are redefined here so the formatting
// helpers compile and are testable on every OS.
const (
	serviceStopped         = 1
	serviceStartPending    = 2
	serviceStopPending     = 3
	serviceRunning         = 4
	serviceContinuePending = 5
	servicePausePending    = 6
	servicePaused          = 7
)

// serviceInfo is the subset of SCM data the read-only service queries expose.
type serviceInfo struct {
	Name        string
	Description string
	State       uint32
	PID         uint32
	ExitCode    uint32
}

// systemdStates maps an SCM state onto the ActiveState and SubState values
// systemctl reports, so Gateway consumers see the same shape on every OS.
func systemdStates(state uint32) (active, sub string) {
	switch state {
	case serviceStopped:
		return "inactive", "dead"
	case serviceStartPending:
		return "activating", "start"
	case serviceStopPending:
		return "deactivating", "stop"
	case serviceRunning:
		return "active", "running"
	case serviceContinuePending:
		return "activating", "continue"
	case servicePausePending:
		return "deactivating", "pause"
	case servicePaused:
		return "active", "paused"
	default:
		return "unknown", fmt.Sprintf("state-%d", state)
	}
}

// formatServiceShow renders info like `systemctl show --property=...`.
func formatServiceShow(info serviceInfo) string {
	active, sub := systemdStates(info.State)
	return fmt.Sprintf("Id=%s\nDescription=%s\nLoadState=loaded\nActiveState=%s\nSubState=%s\nMainPID=%d\nExecMainStatus=%d\n",
		info.Name, info.Description, active, sub, info.PID, info.ExitCode)
}

// formatServiceNotFound renders the output for a service that does not
// exist, like `systemctl show` does for an unknown unit.
func formatServiceNotFound(name string) string {
	return fmt.Sprintf("Id=%s\nDescription=\nLoadState=not-found\nActiveState=inactive\nSubState=dead\nMainPID=0\nExecMainStatus=0\n", name)
}

// formatServiceUnitLine renders one line like `systemctl list-units --plain`:
// name, load state, active state, sub state, description.
func formatServiceUnitLine(info serviceInfo) string {
	active, sub := systemdStates(info.State)
	return fmt.Sprintf("%s loaded %s %s %s\n", info.Name, active, sub, info.Description)
}

// journalXPath builds the event query for events at or after since. A
// non-empty levelClause (a condition on Level) restricts the severity. Empty
// names and names containing a single quote are skipped (XPath 1.0 has no way
// to escape it; callers validate the primary unit name beforehand). When names
// remain, the query also matches only events logged by a provider named like
// one of them, or whose event data names one of them.
func journalXPath(since time.Time, levelClause string, names ...string) string {
	var matches []string
	for _, name := range names {
		if name == "" || strings.ContainsRune(name, '\'') {
			continue
		}
		matches = append(matches, fmt.Sprintf("System[Provider[@Name='%s']]", name), fmt.Sprintf("EventData[Data='%s']", name))
	}
	query := fmt.Sprintf("System[TimeCreated[@SystemTime>='%s']]", since.UTC().Format("2006-01-02T15:04:05.000Z"))
	if levelClause != "" {
		query += fmt.Sprintf(" and System[%s]", levelClause)
	}
	if len(matches) > 0 {
		query += fmt.Sprintf(" and (%s)", strings.Join(matches, " or "))
	}
	return "*[" + query + "]"
}

// eventLine is one rendered event: its UTC time, the channel it was read
// from, its record ID within that channel, and one output line.
type eventLine struct {
	At       time.Time
	Channel  string
	RecordID uint64
	Text     string
}

// eventXML holds the fields of a Windows event XML document that
// formatEventXML renders.
type eventXML struct {
	System struct {
		Provider struct {
			Name string `xml:"Name,attr"`
		} `xml:"Provider"`
		EventID       int    `xml:"EventID"`
		Level         int    `xml:"Level"`
		Channel       string `xml:"Channel"`
		EventRecordID uint64 `xml:"EventRecordID"`
		TimeCreated   struct {
			SystemTime string `xml:"SystemTime,attr"`
		} `xml:"TimeCreated"`
	} `xml:"System"`
	EventData struct {
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"Data"`
	} `xml:"EventData"`
}

var eventLevelNames = map[int]string{1: "Critical", 2: "Error", 3: "Warning", 4: "Information", 5: "Verbose"}

// formatEventXML renders one event as a single journal-like line:
// "<UTC time> <channel> <provider>[<id>] <level>: name=value ...".
func formatEventXML(raw string) (eventLine, error) {
	var event eventXML
	if err := xml.Unmarshal([]byte(raw), &event); err != nil {
		return eventLine{}, fmt.Errorf("event xml: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, event.System.TimeCreated.SystemTime)
	if err != nil {
		return eventLine{}, fmt.Errorf("event time %q: %w", event.System.TimeCreated.SystemTime, err)
	}
	level, ok := eventLevelNames[event.System.Level]
	if !ok {
		level = "Information" // level 0 (LogAlways) is reported as informational
	}
	var data []string
	for _, d := range event.EventData.Data {
		if d.Name != "" {
			data = append(data, d.Name+"="+d.Value)
		} else {
			data = append(data, d.Value)
		}
	}
	line := fmt.Sprintf("%s %s %s[%d] %s: %s\n", at.UTC().Format("2006-01-02T15:04:05.000Z"),
		event.System.Channel, event.System.Provider.Name, event.System.EventID, level, strings.Join(data, " "))
	return eventLine{At: at, RecordID: event.System.EventRecordID, Text: line}, nil
}

// mergeEvents combines events from several channels, newest first, and keeps
// at most limit of them.
func mergeEvents(limit int, chunks ...[]eventLine) []eventLine {
	var all []eventLine
	for _, chunk := range chunks {
		all = append(all, chunk...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.After(all[j].At) })
	if len(all) > limit {
		all = all[:limit]
	}
	return all
}

func joinEvents(events []eventLine) string {
	var b strings.Builder
	for _, e := range events {
		b.WriteString(e.Text)
		if !strings.HasSuffix(e.Text, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.String()
}
