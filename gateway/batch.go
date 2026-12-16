package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"command-relay-mcp/internal/proto"
	"command-relay-mcp/internal/version"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxBatchEntries  = 100
	maxBatchCalls    = 300
	batchConcurrency = 16
	// Keeps the millisecond-to-Duration conversion far from overflow, which
	// would silently turn a huge timeout into none.
	maxCallTimeoutMs = 24 * 60 * 60 * 1000

	batchToolName = "batch_call"

	batchStatusOK      = "ok"
	batchStatusError   = "error"
	batchStatusOffline = "offline"

	batchCodeToolError = "tool_error"
)

// batchProtoCodes lists every proto.Err* code so a tool error's text
// prefix ("<code>: <message>", see proto.RPCError.Error) can be mapped
// back to its code. Go cannot enumerate constants, so a test compares the
// list against the codes declared in message.go.
var batchProtoCodes = []string{
	proto.ErrDeviceOffline,
	proto.ErrUnsupported,
	proto.ErrProcessNotFound,
	proto.ErrPermissionDenied,
	proto.ErrSandboxViolation,
	proto.ErrInvalidRequest,
	proto.ErrTimeout,
	proto.ErrTransportLost,
	proto.ErrExecutionUnknown,
	proto.ErrInternal,
	proto.ErrFileTooLarge,
	proto.ErrChecksumMismatch,
	proto.ErrSnapshotChanged,
	proto.ErrSnapshotExpired,
	proto.ErrArchiveTooLarge,
	proto.ErrNoInteractiveSession,
	proto.ErrSecureDesktopActive,
	proto.ErrCaptureHelperUnavailable,
	proto.ErrCaptureFailed,
	proto.ErrScreenshotTooLarge,
	proto.ErrWindowNotFound,
	proto.ErrAmbiguousWindow,
	proto.ErrFocusFailed,
	proto.ErrTargetMismatch,
	proto.ErrTargetElevated,
	proto.ErrInputFailed,
	proto.ErrElevatedInputUnavailable,
}

// schemaValidationPrefix starts the text of the SDK's input-schema
// failure result.
const schemaValidationPrefix = `validating "arguments"`

type BatchCallParams struct {
	Calls []BatchCallEntry `json:"calls"`
	// CallTimeoutMs bounds each expanded call, starting once the call gets
	// a concurrency slot. 0 or omitted means no per-call timeout.
	CallTimeoutMs int `json:"call_timeout_ms,omitempty"`
}

type BatchCallEntry struct {
	ID        string         `json:"id,omitempty"`
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
	// DeviceIDs and AllDevices fan the call out, injecting device_id into
	// Arguments once per target. They are mutually exclusive, and Arguments
	// must not carry device_id then.
	DeviceIDs  []string `json:"device_ids,omitempty"`
	AllDevices bool     `json:"all_devices,omitempty"`
}

type BatchCallError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type BatchCallItem struct {
	Index    int             `json:"index"`
	ID       string          `json:"id,omitempty"`
	Tool     string          `json:"tool"`
	DeviceID string          `json:"device_id,omitempty"`
	Status   string          `json:"status"`
	Result   any             `json:"result,omitempty"`
	Error    *BatchCallError `json:"error,omitempty"`
}

type BatchCallResult struct {
	Results []BatchCallItem `json:"results"`
}

// plannedCall is one expanded call. item is pre-filled (and done set)
// when the entry failed validation; such a call is never dispatched.
type plannedCall struct {
	item     BatchCallItem
	args     map[string]any
	deviceID string
	done     bool
}

func registerBatchTool(server, dispatch *mcp.Server, reg *Registry, audit *AuditLog) {
	mcp.AddTool(server, &mcp.Tool{
		Name: batchToolName,
		Description: "Run several independent tool calls in one request and get one result per call. " +
			"An entry may fan out to device_ids (or all_devices) when its tool is read-only or command_exec; " +
			"each device gets its own result, with an explicit offline status for devices that are not connected. " +
			"Results carry the entry's optional id and its index. Single calls of every tool are unchanged.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in BatchCallParams) (*mcp.CallToolResult, BatchCallResult, error) {
		clientName := auditClientName(req.ClientInfo(), requestHeader(req.Extra))
		out, err := runBatch(ctx, dispatch, reg, audit, clientName, in)
		return nil, out, err
	})
}

// runBatch writes one audit record per expanded call, under clientName,
// because the calls reach dispatch through an in-memory client whose own
// identity says nothing about the real caller.
func runBatch(ctx context.Context, dispatch *mcp.Server, reg *Registry, audit *AuditLog, clientName string, in BatchCallParams) (BatchCallResult, error) {
	if err := validateBatch(in); err != nil {
		return BatchCallResult{}, err
	}

	// Dispatching through an in-memory client reuses each tool's handler and
	// input-schema validation, so a batched call cannot diverge from a direct one.
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := dispatch.Connect(ctx, serverTransport, nil)
	if err != nil {
		return BatchCallResult{}, fmt.Errorf("batch: connect in-memory server session: %w", err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "batch-call", Version: version.Version}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		return BatchCallResult{}, fmt.Errorf("batch: connect in-memory client session: %w", err)
	}
	defer session.Close()

	readOnly := map[string]bool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return BatchCallResult{}, fmt.Errorf("batch: list tools: %w", err)
		}
		readOnly[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	}

	var calls []plannedCall
	for i, entry := range in.Calls {
		calls = append(calls, expandEntry(reg, readOnly, i, entry)...)
	}
	if len(calls) > maxBatchCalls {
		return BatchCallResult{}, fmt.Errorf("batch expands to %d calls, exceeding the limit of %d", len(calls), maxBatchCalls)
	}

	timeout := time.Duration(in.CallTimeoutMs) * time.Millisecond
	items := make([]BatchCallItem, len(calls))
	starts := make([]time.Time, len(calls))
	durations := make([]time.Duration, len(calls))
	batchStart := time.Now()
	for i := range starts {
		starts[i] = batchStart
	}
	sem := make(chan struct{}, batchConcurrency)
	var wg sync.WaitGroup
	for i := range calls {
		if calls[i].done {
			items[i] = calls[i].item
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				items[i] = failedItem(calls[i], proto.ErrTimeout, "batch canceled before the call was dispatched")
				return
			}
			starts[i] = time.Now()
			items[i] = dispatchCall(ctx, session, reg, calls[i], timeout)
			durations[i] = time.Since(starts[i])
		}()
	}
	wg.Wait()

	for i, item := range items {
		args, _ := json.Marshal(calls[i].args)
		code := ""
		if item.Status != batchStatusOK {
			code = batchCodeToolError
			if item.Error != nil {
				code = item.Error.Code
			}
		}
		audit.Record(newAuditRecord(starts[i], durations[i], clientName, item.Tool, args, code))
	}

	counts := map[string]int{}
	for _, item := range items {
		counts[item.Status]++
	}
	log.Printf("gateway: batch_call: %d entries, %d calls: %d ok, %d error, %d offline",
		len(in.Calls), len(items), counts[batchStatusOK], counts[batchStatusError], counts[batchStatusOffline])
	return BatchCallResult{Results: items}, nil
}

func validateBatch(in BatchCallParams) error {
	if len(in.Calls) == 0 {
		return errors.New("calls must contain at least 1 entry")
	}
	if len(in.Calls) > maxBatchEntries {
		return fmt.Errorf("calls must contain at most %d entries (got %d)", maxBatchEntries, len(in.Calls))
	}
	if in.CallTimeoutMs < 0 {
		return fmt.Errorf("call_timeout_ms must not be negative (got %d)", in.CallTimeoutMs)
	}
	if in.CallTimeoutMs > maxCallTimeoutMs {
		return fmt.Errorf("call_timeout_ms must be at most %d (got %d)", maxCallTimeoutMs, in.CallTimeoutMs)
	}
	// Counts explicit device_ids only, before any call list is built;
	// all_devices targets are counted by runBatch after expansion.
	listed := 0
	for _, entry := range in.Calls {
		listed += max(1, len(entry.DeviceIDs))
	}
	if listed > maxBatchCalls {
		return fmt.Errorf("batch expands to %d calls, exceeding the limit of %d", listed, maxBatchCalls)
	}
	seen := map[string]bool{}
	for _, entry := range in.Calls {
		if entry.ID == "" {
			continue
		}
		if seen[entry.ID] {
			return fmt.Errorf("duplicate id %q", entry.ID)
		}
		seen[entry.ID] = true
	}
	return nil
}

func failedItem(c plannedCall, code, message string) BatchCallItem {
	item := c.item
	item.Status = batchStatusError
	if code == proto.ErrDeviceOffline {
		item.Status = batchStatusOffline
	}
	item.Error = &BatchCallError{Code: code, Message: message}
	return item
}

// expandEntry turns one entry into one call per fan-out target, or a
// single pre-failed call when the entry is invalid, so that one bad entry
// never discards the others.
func expandEntry(reg *Registry, readOnly map[string]bool, index int, e BatchCallEntry) []plannedCall {
	base := BatchCallItem{Index: index, ID: e.ID, Tool: e.Tool}
	invalid := func(format string, args ...any) []plannedCall {
		c := plannedCall{item: base, done: true, args: e.Arguments}
		c.item = failedItem(c, proto.ErrInvalidRequest, fmt.Sprintf(format, args...))
		return []plannedCall{c}
	}

	if e.Tool == "" {
		return invalid("tool is required")
	}
	if e.Tool == batchToolName {
		return invalid("%s cannot be nested in a batch", batchToolName)
	}
	isReadOnly, known := readOnly[e.Tool]
	if !known {
		return invalid("unknown tool %q", e.Tool)
	}

	if e.DeviceIDs == nil && !e.AllDevices {
		deviceID, _ := e.Arguments["device_id"].(string)
		return []plannedCall{{item: BatchCallItem{Index: index, ID: e.ID, Tool: e.Tool, DeviceID: deviceID}, args: e.Arguments, deviceID: deviceID}}
	}

	switch {
	case e.DeviceIDs != nil && e.AllDevices:
		return invalid("device_ids and all_devices are mutually exclusive")
	case !isReadOnly && e.Tool != "command_exec":
		return invalid("fan-out is only supported for read-only tools and command_exec, not %q", e.Tool)
	}
	if _, ok := e.Arguments["device_id"]; ok {
		return invalid("arguments must not contain device_id when device_ids or all_devices is set")
	}

	var targets []string
	if e.AllDevices {
		for _, d := range reg.List() {
			targets = append(targets, d.DeviceID)
		}
		slices.Sort(targets)
	} else {
		if len(e.DeviceIDs) == 0 {
			return invalid("device_ids must not be empty")
		}
		seen := map[string]bool{}
		for _, id := range e.DeviceIDs {
			if id == "" {
				return invalid("device_ids must not contain an empty device id")
			}
			if seen[id] {
				return invalid("device_ids contains %q more than once", id)
			}
			seen[id] = true
		}
		targets = e.DeviceIDs
	}

	calls := make([]plannedCall, 0, len(targets))
	for _, id := range targets {
		args := make(map[string]any, len(e.Arguments)+1)
		for k, v := range e.Arguments {
			args[k] = v
		}
		args["device_id"] = id
		calls = append(calls, plannedCall{
			item: BatchCallItem{Index: index, ID: e.ID, Tool: e.Tool, DeviceID: id},
			args: args, deviceID: id,
		})
	}
	return calls
}

func dispatchCall(ctx context.Context, session *mcp.ClientSession, reg *Registry, c plannedCall, timeout time.Duration) BatchCallItem {
	if c.deviceID != "" {
		if _, ok := reg.Get(c.deviceID); !ok {
			log.Printf("gateway: routing failure: device %q is offline for batch %s", c.deviceID, c.item.Tool)
			return failedItem(c, proto.ErrDeviceOffline, fmt.Sprintf("device %q is offline", c.deviceID))
		}
	}

	callCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	res, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: c.item.Tool, Arguments: c.args})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || callCtx.Err() != nil {
			return failedItem(c, proto.ErrTimeout, fmt.Sprintf("call did not complete: %v", err))
		}
		return failedItem(c, batchCodeToolError, err.Error())
	}
	if res.IsError {
		code, message := classifyToolError(res)
		return failedItem(c, code, message)
	}
	item := c.item
	item.Status = batchStatusOK
	item.Result = res.StructuredContent
	return item
}

func classifyToolError(res *mcp.CallToolResult) (code, message string) {
	for _, content := range res.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			message = text.Text
			break
		}
	}
	for _, known := range batchProtoCodes {
		if strings.HasPrefix(message, known+": ") {
			return known, strings.TrimPrefix(message, known+": ")
		}
	}
	if strings.HasPrefix(message, schemaValidationPrefix) {
		return proto.ErrInvalidRequest, message
	}
	return batchCodeToolError, message
}
