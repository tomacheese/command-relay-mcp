package agent

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"sort"
	"strings"
	"syscall"
	"time"

	"command-relay-mcp/internal/proto"
)

// The helpers in this file back the Windows journal_query but carry no OS
// tag, so they are unit-testable on every platform.

var journalChannelAllowlist = []string{"System", "Application", "Security", "Microsoft-Windows-PowerShell/Operational"}

// journalChannels is the channel selection when no channel is given.
var journalChannels = []string{"System", "Application"}

const (
	journalCursorPrefixWindows = "jw1:"
	journalCursorMaxLength     = 1024

	// Event Log error numbers from winerror.h, matched by value so the
	// mapping is testable without the Windows package.
	errnoAccessDenied    = syscall.Errno(5)
	errnoChannelNotFound = syscall.Errno(15007)
)

func okResult(stdout string) ReadQueryResult {
	code := 0
	return ReadQueryResult{Stdout: stdout, ExitCode: &code}
}

func internalQueryError(message string) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInternal, Message: message}
}

// journalChannelSelection resolves the channel parameter. An empty value
// selects the default channels; otherwise it must name an allowlisted channel,
// compared case-insensitively.
func journalChannelSelection(channel string) ([]string, *proto.RPCError) {
	if channel == "" {
		return journalChannels, nil
	}
	for _, allowed := range journalChannelAllowlist {
		if strings.EqualFold(channel, allowed) {
			return []string{allowed}, nil
		}
	}
	return nil, invalidReadQuery("channel is not supported")
}

// journalLevelClause maps a journald priority name onto a condition on the
// Event Log Level, meaning "this severity or more severe". Level 0
// (LogAlways) is shown as Information, so only notice, info and debug match it.
func journalLevelClause(level string) (string, *proto.RPCError) {
	switch level {
	case "", "debug":
		return "", nil
	case "emerg", "alert", "crit":
		return "Level>=1 and Level<=1", nil
	case "err":
		return "Level>=1 and Level<=2", nil
	case "warning":
		return "Level>=1 and Level<=3", nil
	case "notice", "info":
		return "Level<=4", nil
	}
	return "", invalidReadQuery("level must be one of emerg, alert, crit, err, warning, notice, info, debug")
}

// journalCursorEntry is a position in one channel: events strictly after
// (At, RecordID), ordered by time first. Record IDs restart when a log is
// cleared, so they only break ties at the same instant.
type journalCursorEntry struct {
	Channel  string
	At       int64 // UTC unix nanoseconds
	RecordID uint64
}

type journalCursorWire struct {
	Channel  string `json:"c"`
	At       int64  `json:"t"`
	RecordID uint64 `json:"r"`
}

func journalStartEntries(channels []string, since time.Time) []journalCursorEntry {
	entries := make([]journalCursorEntry, len(channels))
	for i, channel := range channels {
		entries[i] = journalCursorEntry{Channel: channel, At: since.UnixNano()}
	}
	return entries
}

// lowerBound is the XPath start time: the entry time floored to the
// millisecond, which is the precision of the query literal. Events at or
// before the entry are dropped by isAfterCursor.
func (c journalCursorEntry) lowerBound() time.Time {
	return time.Unix(0, c.At).UTC().Truncate(time.Millisecond)
}

func isAfterCursor(e eventLine, c journalCursorEntry) bool {
	at := e.At.UnixNano()
	return at > c.At || (at == c.At && e.RecordID > c.RecordID)
}

func encodeJournalCursor(entries []journalCursorEntry) string {
	wire := make([]journalCursorWire, len(entries))
	for i, e := range entries {
		wire[i] = journalCursorWire(e)
	}
	body, _ := json.Marshal(wire) // plain structs of strings and integers cannot fail to marshal
	return journalCursorPrefixWindows + base64.RawURLEncoding.EncodeToString(body)
}

// decodeJournalCursor parses a cursor and returns its entries in the order of
// channels. The cursor must name exactly the queried channels.
func decodeJournalCursor(cursor string, channels []string) ([]journalCursorEntry, *proto.RPCError) {
	encoded, ok := strings.CutPrefix(cursor, journalCursorPrefixWindows)
	if !ok {
		return nil, invalidReadQuery("cursor is not a journal_query cursor")
	}
	invalid := invalidReadQuery("cursor is invalid")
	if len(cursor) > journalCursorMaxLength {
		return nil, invalid
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, invalid
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var wire []journalCursorWire
	if err := decoder.Decode(&wire); err != nil {
		return nil, invalid
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, invalid
	}
	if len(wire) != len(channels) {
		return nil, invalid
	}
	entries := make([]journalCursorEntry, len(channels))
	for i, channel := range channels {
		found := false
		for _, w := range wire {
			if w.Channel != channel {
				continue
			}
			if found || w.At <= 0 {
				return nil, invalid
			}
			entries[i] = journalCursorEntry(w)
			found = true
		}
		if !found {
			return nil, invalid
		}
	}
	return entries, nil
}

// mergeForward combines events from several channels, oldest first, and keeps
// at most limit of them. Ties on time are ordered by channel, then record ID,
// so the order is the same on every call.
func mergeForward(limit int, chunks ...[]eventLine) []eventLine {
	var all []eventLine
	for _, chunk := range chunks {
		all = append(all, chunk...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		return a.RecordID < b.RecordID
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return all
}

// journalPageInput is one finished read: the events read per channel (in
// read order: ascending when Forward, newest first otherwise), the merged
// page cut to Lines, and the cursor entries the read started from.
type journalPageInput struct {
	Forward  bool
	Lines    int
	Channels []string
	Incoming []journalCursorEntry
	Read     [][]eventLine
	Page     []eventLine
}

// shapeJournalPage renders the page and the cursor to resume after it. A page
// cut short by the output limit has no cursor, because resuming after the
// last whole event could not account for the bytes that were dropped.
func shapeJournalPage(in journalPageInput) ReadQueryResult {
	result := okResult(joinEvents(in.Page))
	if len(result.Stdout) > proto.MaxCommandOutputBytes {
		result.Stdout = result.Stdout[:proto.MaxCommandOutputBytes]
		result.StdoutTruncated = true
		result.HasMore = in.Forward
		return result
	}
	entries := make([]journalCursorEntry, len(in.Channels))
	for i, channel := range in.Channels {
		entries[i] = in.Incoming[i]
		if in.Forward {
			for _, e := range in.Page {
				if e.Channel == channel {
					entries[i] = journalCursorEntry{Channel: channel, At: e.At.UnixNano(), RecordID: e.RecordID}
				}
			}
		} else if len(in.Read[i]) > 0 {
			newest := in.Read[i][0]
			entries[i] = journalCursorEntry{Channel: channel, At: newest.At.UnixNano(), RecordID: newest.RecordID}
		}
	}
	if in.Forward && len(in.Page) >= in.Lines {
		raiseToPageEnd(entries, in.Page[len(in.Page)-1])
	}
	result.NextCursor = encodeJournalCursor(entries)
	result.HasMore = in.Forward && len(in.Page) >= in.Lines
	return result
}

// raiseToPageEnd moves every channel's entry to at least the end of a full
// page, in mergeForward order. Channels are read in record order, which need
// not be time order, so a later read could otherwise start before the page end.
func raiseToPageEnd(entries []journalCursorEntry, last eventLine) {
	for i, e := range entries {
		floor := journalCursorEntry{Channel: e.Channel, At: last.At.UnixNano()}
		switch {
		case e.Channel < last.Channel:
			floor.RecordID = math.MaxUint64
		case e.Channel == last.Channel:
			floor.RecordID = last.RecordID
		}
		if floor.At > e.At || (floor.At == e.At && floor.RecordID > e.RecordID) {
			entries[i] = floor
		}
	}
}

// mapEventLogError turns a failed Event Log call on channel into the error
// the caller sees, naming the channel and the cause when it is known.
func mapEventLogError(channel string, err error) *proto.RPCError {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		switch errno {
		case errnoAccessDenied:
			return &proto.RPCError{Code: proto.ErrPermissionDenied, Message: "channel " + channel + " is not readable by the Agent account (access denied)"}
		case errnoChannelNotFound:
			return invalidReadQuery("channel " + channel + " does not exist on this machine")
		}
	}
	return internalQueryError("event log could not be queried for channel " + channel)
}
