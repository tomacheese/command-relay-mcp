package agent

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	"command-relay-mcp/internal/proto"
)

var journalChannels = []string{"System", "Application"}

// platformQuery maps the systemd/journal/tmux operations onto their Windows
// counterparts: the Service Control Manager for services, the Event Log for
// the journal, the Task Scheduler for scheduled_tasks, and an unsupported
// error for tmux. Everything else (git,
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

func okResult(stdout string) ReadQueryResult {
	code := 0
	return ReadQueryResult{Stdout: stdout, ExitCode: &code}
}

// openSCM connects with the minimum rights a read-only query needs, so the
// queries work for a non-administrator service account.
func openSCM() (*mgr.Mgr, error) {
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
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

func internalQueryError(message string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInternal, Message: message}
}

func queryServiceStatus(name string) (any, *proto.RPCError) {
	m, err := openSCM()
	if err != nil {
		return nil, internalQueryError("service control manager is unavailable")
	}
	defer m.Disconnect()
	info, _, err := readServiceInfo(m, name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return okResult(formatServiceNotFound(name)), nil
	}
	if err != nil {
		return nil, internalQueryError("service could not be queried")
	}
	return okResult(formatServiceShow(info)), nil
}

func queryServiceUnits(ctx context.Context) (any, *proto.RPCError) {
	m, err := openSCM()
	if err != nil {
		return nil, internalQueryError("service control manager is unavailable")
	}
	defer m.Disconnect()
	names, err := m.ListServices()
	if err != nil {
		return nil, internalQueryError("services could not be listed")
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
	if !readQueryUnitPattern.MatchString(p.Unit) {
		return nil, invalidReadQuery("unit is invalid")
	}
	if isForwardPaging(p) {
		return nil, &proto.RPCError{Code: proto.ErrUnsupported, Message: "cursor and order oldest are not supported for journal_query on Windows"}
	}
	lines, err := boundedInteger(p.Lines, readQueryDefaultLines, readQueryMaxLines)
	if err != nil {
		return nil, invalidReadQuery("lines must be between 1 and 500")
	}
	sinceText, err := boundedJournalSince(p.Since)
	if err != nil {
		return nil, invalidReadQuery("since must be an RFC3339 timestamp within the last 30 days")
	}
	since, err := time.Parse(time.RFC3339, sinceText)
	if err != nil {
		return nil, internalQueryError("since could not be parsed")
	}

	names := []string{p.Unit}
	if displayName := serviceDisplayName(p.Unit); displayName != "" {
		names = append(names, displayName)
	}
	xpath := journalXPath(since, names...)

	ctx, cancel := context.WithTimeout(ctx, readQueryTimeout)
	defer cancel()
	var chunks [][]eventLine
	for _, channel := range journalChannels {
		events, err := queryChannelEvents(ctx, channel, xpath, lines)
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return ReadQueryResult{TimedOut: true}, nil
		case errors.Is(err, context.Canceled):
			return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}
		case err != nil:
			return nil, internalQueryError("event log could not be queried")
		}
		chunks = append(chunks, events)
	}
	merged := joinEvents(mergeEvents(lines, chunks...))
	result := okResult(merged)
	if len(merged) > proto.MaxCommandOutputBytes {
		result.Stdout = merged[:proto.MaxCommandOutputBytes]
		result.StdoutTruncated = true
	}
	return result, nil
}

// serviceDisplayName returns the display name of the named service, or ""
// when it cannot be read: Service Control Manager events identify a service
// by display name in their event data.
func serviceDisplayName(name string) string {
	m, err := openSCM()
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
