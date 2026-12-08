package agent

import (
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"time"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"

	"command-relay-mcp/internal/proto"
)

const (
	taskEnumHidden = 1
	sFalse         = 1 // CoInitializeEx: COM was already initialised on this thread.
)

// scheduledTasksResult carries the worker's outcome over a buffered channel so
// a worker abandoned after a timeout never blocks on send.
type scheduledTasksResult struct {
	scan scheduledTaskScan
	err  error
}

func (h *ReadQueryHandlers) queryScheduledTasks(ctx context.Context, p ReadQueryParams) (any, *proto.RPCError) {
	limit, rpcErr := scheduledTasksLimit(p.Limit)
	if rpcErr != nil {
		return nil, rpcErr
	}
	ctx, cancel := context.WithTimeout(ctx, readQueryTimeout)
	defer cancel()

	done := make(chan scheduledTasksResult, 1)
	go func() {
		scan, err := scanScheduledTasks(ctx)
		done <- scheduledTasksResult{scan, err}
	}()
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ReadQueryResult{TimedOut: true}, nil
		}
		return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}
	case res := <-done:
		if res.err != nil {
			if errors.Is(res.err, context.DeadlineExceeded) {
				return ReadQueryResult{TimedOut: true}, nil
			}
			if errors.Is(res.err, context.Canceled) {
				return nil, &proto.RPCError{Code: proto.ErrTimeout, Message: "read query was canceled"}
			}
			return nil, internalQueryError("task scheduler is unavailable")
		}
		text, err := renderScheduledTasks(res.scan, limit, time.Local)
		if err != nil {
			return nil, internalQueryError("scheduled tasks could not be rendered")
		}
		return okResult(text), nil
	}
}

// scanScheduledTasks walks every task folder through the Task Scheduler COM
// API. The thread stays locked and is never unlocked: Go then retires it with
// the goroutine, so COM state cannot leak into an unrelated goroutine.
func scanScheduledTasks(ctx context.Context) (scheduledTaskScan, error) {
	runtime.LockOSThread()
	if err := ole.CoInitializeEx(0, ole.COINIT_MULTITHREADED); err != nil {
		var oleErr *ole.OleError
		if !errors.As(err, &oleErr) || oleErr.Code() != sFalse {
			return scheduledTaskScan{}, fmt.Errorf("CoInitializeEx: %w", err)
		}
	}
	defer ole.CoUninitialize()

	unknown, err := oleutil.CreateObject("Schedule.Service")
	if err != nil {
		return scheduledTaskScan{}, fmt.Errorf("create Schedule.Service: %w", err)
	}
	defer unknown.Release()
	service, err := unknown.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return scheduledTaskScan{}, fmt.Errorf("query IDispatch: %w", err)
	}
	defer service.Release()
	if _, err := oleutil.CallMethod(service, "Connect"); err != nil {
		return scheduledTaskScan{}, fmt.Errorf("connect: %w", err)
	}
	rootVar, err := oleutil.CallMethod(service, "GetFolder", `\`)
	if err != nil {
		return scheduledTaskScan{}, fmt.Errorf("open root folder: %w", err)
	}
	defer rootVar.Clear()

	var scan scheduledTaskScan
	if err := walkTaskFolder(ctx, rootVar.ToIDispatch(), &scan); err != nil {
		return scheduledTaskScan{}, err
	}
	return scan, nil
}

func walkTaskFolder(ctx context.Context, folder *ole.IDispatch, scan *scheduledTaskScan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := collectFolderTasks(folder, scan); err != nil {
		scan.UnreadableFolders++
	}
	err := forEachCollectionItem(folder, "GetFolders", func(sub *ole.IDispatch) error {
		return walkTaskFolder(ctx, sub, scan)
	}, func() { scan.UnreadableFolders++ })
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		scan.UnreadableFolders++
	}
	return nil
}

func collectFolderTasks(folder *ole.IDispatch, scan *scheduledTaskScan) error {
	return forEachCollectionItem(folder, "GetTasks", func(task *ole.IDispatch) error {
		raw, err := readScheduledTask(task)
		if err != nil {
			scan.UnreadableTasks++
			return nil
		}
		scan.Tasks = append(scan.Tasks, raw)
		return nil
	}, func() { scan.UnreadableTasks++ })
}

// forEachCollectionItem calls method on owner (GetTasks or GetFolders), then fn
// for each item of the returned 1-based COM collection. A failure to obtain the
// collection is returned; onItemError runs when one item cannot be fetched.
func forEachCollectionItem(owner *ole.IDispatch, method string, fn func(*ole.IDispatch) error, onItemError func()) error {
	flags := 0
	if method == "GetTasks" {
		flags = taskEnumHidden
	}
	collVar, err := oleutil.CallMethod(owner, method, flags)
	if err != nil {
		return err
	}
	defer collVar.Clear()
	coll := collVar.ToIDispatch()
	countVar, err := oleutil.GetProperty(coll, "Count")
	if err != nil {
		return err
	}
	count := int(countVar.Val)
	countVar.Clear()
	for i := 1; i <= count; i++ {
		itemVar, err := oleutil.GetProperty(coll, "Item", i)
		if err != nil {
			if onItemError != nil {
				onItemError()
			}
			continue
		}
		err = fn(itemVar.ToIDispatch())
		itemVar.Clear()
		if err != nil {
			return err
		}
	}
	return nil
}

func readScheduledTask(task *ole.IDispatch) (rawScheduledTask, error) {
	var raw rawScheduledTask
	var err error
	if raw.Name, err = stringProperty(task, "Name"); err != nil {
		return raw, err
	}
	if raw.Path, err = stringProperty(task, "Path"); err != nil {
		return raw, err
	}
	state, err := intProperty(task, "State")
	if err != nil {
		return raw, err
	}
	raw.State = int(state)
	enabled, err := oleutil.GetProperty(task, "Enabled")
	if err != nil {
		return raw, err
	}
	raw.Enabled = enabled.Val != 0
	enabled.Clear()
	if raw.LastRun, err = dateProperty(task, "LastRunTime"); err != nil {
		return raw, err
	}
	if raw.NextRun, err = dateProperty(task, "NextRunTime"); err != nil {
		return raw, err
	}
	result, err := intProperty(task, "LastTaskResult")
	if err != nil {
		return raw, err
	}
	raw.LastResult = int32(result)
	return raw, nil
}

func stringProperty(obj *ole.IDispatch, name string) (string, error) {
	v, err := oleutil.GetProperty(obj, name)
	if err != nil {
		return "", err
	}
	defer v.Clear()
	return v.ToString(), nil
}

func intProperty(obj *ole.IDispatch, name string) (int64, error) {
	v, err := oleutil.GetProperty(obj, name)
	if err != nil {
		return 0, err
	}
	defer v.Clear()
	return v.Val, nil
}

// dateProperty returns the raw OLE date. go-ole's VARIANT.Value converts
// VT_DATE to a time.Time, which would hide the exact sentinel values.
func dateProperty(obj *ole.IDispatch, name string) (float64, error) {
	v, err := oleutil.GetProperty(obj, name)
	if err != nil {
		return 0, err
	}
	defer v.Clear()
	if v.VT != ole.VT_DATE {
		return 0, fmt.Errorf("%s has variant type %d, want VT_DATE", name, v.VT)
	}
	return math.Float64frombits(uint64(v.Val)), nil
}
