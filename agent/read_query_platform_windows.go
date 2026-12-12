package agent

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	"command-relay-mcp/internal/proto"
)

// platformQuery maps the systemd/journal/tmux operations onto their Windows
// counterparts: the Service Control Manager for services, the Event Log for
// the journal, the Task Scheduler for scheduled_tasks, and an unsupported
// error for tmux and systemd_timers. Everything else (git,
// docker, GitHub) falls through to the shared implementation.
func (h *ReadQueryHandlers) platformQuery(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError, bool) {
	switch p.Operation {
	case readQuerySystemdStatus:
		if !readQueryUnitPattern.MatchString(p.Unit) {
			return nil, invalidReadQuery("unit is invalid"), true
		}
		result, rpcErr := queryServiceStatus(p.Unit)
		return result, rpcErr, true
	case readQuerySystemdUnits:
		result, rpcErr := queryServiceUnits(ctx)
		return result, rpcErr, true
	case readQuerySystemdTimers:
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "systemd timers are not available on Windows"}, true
	case readQueryJournal:
		result, rpcErr := h.queryEventLog(ctx, p)
		return result, rpcErr, true
	case readQueryScheduledTasks:
		result, rpcErr := h.queryScheduledTasks(ctx, p)
		return result, rpcErr, true
	case readQueryTmuxSessions, readQueryTmuxPanes, readQueryTmuxCapture:
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "tmux is not available on Windows"}, true
	}
	return nil, nil, false
}

// A standard user may connect to the SCM but not enumerate services, so each
// query requests only the rights it uses.
const (
	scmAccessQuery     = windows.SC_MANAGER_CONNECT
	scmAccessEnumerate = windows.SC_MANAGER_CONNECT | windows.SC_MANAGER_ENUMERATE_SERVICE
)

func openSCM(access uint32) (*mgr.Mgr, error) {
	handle, err := windows.OpenSCManager(nil, nil, access)
	if err != nil {
		return nil, err
	}
	return &mgr.Mgr{Handle: handle}, nil
}

func openServiceReadOnly(m *mgr.Mgr, name string) (*mgr.Service, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	handle, err := windows.OpenService(m.Handle, namePtr, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	if err != nil {
		return nil, err
	}
	return &mgr.Service{Name: name, Handle: handle}, nil
}

func readServiceInfo(m *mgr.Mgr, name string) (serviceInfo, string, error) {
	s, err := openServiceReadOnly(m, name)
	if err != nil {
		return serviceInfo{}, "", err
	}
	defer s.Close()
	status, err := s.Query()
	if err != nil {
		return serviceInfo{}, "", err
	}
	info := serviceInfo{Name: name, State: uint32(status.State), PID: status.ProcessId, ExitCode: status.Win32ExitCode}
	cfg, err := s.Config()
	if err != nil {
		return serviceInfo{}, "", err
	}
	info.Description = cfg.Description
	return info, cfg.DisplayName, nil
}

func queryServiceStatus(name string) (any, *proto.RPCError) {
	m, err := openSCM(scmAccessQuery)
	if err != nil {
		return nil, scmQueryError(err, scmConnectDeniedMessage, "service control manager is unavailable")
	}
	defer m.Disconnect()
	info, _, err := readServiceInfo(m, name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return okResult(formatServiceNotFound(name)), nil
	}
	if err != nil {
		return nil, scmQueryError(err, "the Agent account may not query service "+name+" (access denied)", "service could not be queried")
	}
	return okResult(formatServiceShow(info)), nil
}

func queryServiceUnits(ctx context.Context) (any, *proto.RPCError) {
	m, err := openSCM(scmAccessEnumerate)
	if err != nil {
		return nil, scmQueryError(err, scmEnumerateDeniedMessage, "service control manager is unavailable")
	}
	defer m.Disconnect()
	names, err := m.ListServices()
	if err != nil {
		return nil, scmQueryError(err, scmEnumerateDeniedMessage, "services could not be listed")
	}
	var out []byte
	truncated := false
	for _, name := range names {
		if ctx.Err() != nil {
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}
		}
		info, _, err := readServiceInfo(m, name)
		if err != nil {
			continue // a service deleted or locked down between listing and query
		}
		line := formatServiceUnitLine(info)
		if len(out)+len(line) > proto.MaxCommandOutputBytes {
			truncated = true
			break
		}
		out = append(out, line...)
	}
	result := okResult(string(out))
	result.StdoutTruncated = truncated
	return result, nil
}

func (h *ReadQueryHandlers) queryEventLog(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError) {
	if p.Unit != "" && !readQueryUnitPattern.MatchString(p.Unit) {
		return nil, invalidReadQuery("unit is invalid")
	}
	channels, rpcErr := journalChannelSelection(p.Channel)
	if rpcErr != nil {
		return nil, rpcErr
	}
	levelClause, rpcErr := journalLevelClause(p.Level)
	if rpcErr != nil {
		return nil, rpcErr
	}
	lines, err := boundedInteger(p.Lines, readQueryDefaultLines, readQueryMaxLines)
	if err != nil {
		return nil, invalidReadQuery("lines must be between 1 and 500")
	}

	var incoming []journalCursorEntry
	if p.Cursor != "" {
		incoming, rpcErr = decodeJournalCursor(p.Cursor, channels)
		if rpcErr != nil {
			return nil, rpcErr
		}
	} else {
		sinceText, err := boundedJournalSince(p.Since)
		if err != nil {
			return nil, invalidReadQuery("since must be an RFC3339 timestamp within the last 30 days")
		}
		since, err := time.Parse(time.RFC3339, sinceText)
		if err != nil {
			return nil, internalQueryError("since could not be parsed")
		}
		incoming = journalStartEntries(channels, since)
	}

	var names []string
	if p.Unit != "" {
		names = []string{p.Unit}
		if displayName := serviceDisplayName(p.Unit); displayName != "" {
			names = append(names, displayName)
		}
	}

	forward := isForwardPaging(p)
	ctx, cancel := context.WithTimeout(ctx, readQueryTimeout)
	defer cancel()
	chunks := make([][]eventLine, len(channels))
	for i, channel := range channels {
		var skip func(eventLine) bool
		if forward {
			entry := incoming[i]
			skip = func(e eventLine) bool { return !isAfterCursor(e, entry) }
		}
		xpath := journalXPath(incoming[i].lowerBound(), levelClause, names...)
		events, err := queryChannelEvents(ctx, channel, xpath, lines, forward, skip)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return ReadQueryResult{TimedOut: true}, nil
		case errors.Is(err, context.Canceled):
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}
		case err != nil:
			return nil, mapEventLogError(channel, err)
		}
		chunks[i] = events
	}
	page := mergeEvents(lines, chunks...)
	if forward {
		page = mergeForward(lines, chunks...)
	}
	return shapeJournalPage(journalPageInput{Forward: forward, Lines: lines, Channels: channels, Incoming: incoming, Read: chunks, Page: page}), nil
}

// serviceDisplayName returns the display name of the named service, or ""
// when it cannot be read: Service Control Manager events identify a service
// by display name in their event data.
func serviceDisplayName(name string) string {
	m, err := openSCM(scmAccessQuery)
	if err != nil {
		return ""
	}
	defer m.Disconnect()
	_, displayName, err := readServiceInfo(m, name)
	if err != nil {
		return ""
	}
	return displayName
}

// ServiceEnumerationUnavailableReason says why systemd_units cannot work for
// this account, or returns "" when it can or the cause is not a denied right
// (a call then reports the real error).
func ServiceEnumerationUnavailableReason() string {
	m, err := openSCM(scmAccessEnumerate)
	if err != nil {
		if errors.Is(err, errnoAccessDenied) {
			return scmEnumerateDeniedMessage
		}
		return ""
	}
	_ = m.Disconnect()
	return ""
}
