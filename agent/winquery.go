package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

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

const eventTimeLayout = "2006-01-02T15:04:05.999"

// journalXPath builds the event query matching events logged by a provider
// named like one of names, or whose event data names one of them, at or after
// since. Names containing a single quote are skipped because XPath 1.0 has
// no way to escape it; callers validate the primary unit name beforehand.
func journalXPath(since time.Time, names ...string) string {
	var matches []string
	for _, name := range names {
		if name == "" || strings.ContainsRune(name, '\'') {
			continue
		}
		matches = append(matches, fmt.Sprintf("System[Provider[@Name='%s']]", name), fmt.Sprintf("EventData[Data='%s']", name))
	}
	return fmt.Sprintf("*[System[TimeCreated[@SystemTime>='%s']] and (%s)]",
		since.UTC().Format("2006-01-02T15:04:05.000Z"), strings.Join(matches, " or "))
}

// eventLine is one event block from `wevtutil qe /f:text`.
type eventLine struct {
	At   time.Time
	Text string
}

// parseWevtutilText splits `wevtutil qe /f:text` output into events. Each
// event starts with an "Event[n]:" line and carries a "Date:" line; a block
// without a parseable date keeps the zero time.
func parseWevtutilText(out string) []eventLine {
	var events []eventLine
	var current *strings.Builder
	var at time.Time
	flush := func() {
		if current != nil {
			events = append(events, eventLine{At: at, Text: current.String()})
		}
	}
	for _, line := range strings.SplitAfter(out, "\n") {
		if strings.HasPrefix(line, "Event[") {
			flush()
			current = &strings.Builder{}
			at = time.Time{}
		}
		if current == nil {
			continue
		}
		current.WriteString(line)
		if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "Date:") {
			if parsed, err := time.ParseInLocation(eventTimeLayout, strings.TrimSpace(strings.TrimPrefix(trimmed, "Date:")), time.Local); err == nil {
				at = parsed
			}
		}
	}
	flush()
	return events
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
