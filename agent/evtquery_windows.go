package agent

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Event Log query goes through wevtapi.dll, which returns events as
// UTF-16 XML. wevtutil is avoided because its redirected output is written
// in the ANSI code page and corrupts localized text.
var (
	wevtapi      = windows.NewLazySystemDLL("wevtapi.dll")
	procEvtQuery = wevtapi.NewProc("EvtQuery")
	procEvtNext  = wevtapi.NewProc("EvtNext")
	procEvtRend  = wevtapi.NewProc("EvtRender")
	procEvtClose = wevtapi.NewProc("EvtClose")
)

const (
	evtQueryChannelPath      = 0x1
	evtQueryReverseDirection = 0x200
	evtRenderEventXML        = 1
	evtNextBatch             = 16
	evtNextTimeoutMs         = 2000
)

func evtClose(handle uintptr) { procEvtClose.Call(handle) }

// queryChannelEvents returns up to limit events of channel matching xpath,
// rendered through formatEventXML: oldest first when forward, newest first
// otherwise. Events for which skip returns true are dropped and do not count
// toward limit; skip may be nil.
func queryChannelEvents(ctx context.Context, channel, xpath string, limit int, forward bool, skip func(eventLine) bool) ([]eventLine, error) {
	channelPtr, err := windows.UTF16PtrFromString(channel)
	if err != nil {
		return nil, err
	}
	xpathPtr, err := windows.UTF16PtrFromString(xpath)
	if err != nil {
		return nil, err
	}
	flags := uintptr(evtQueryChannelPath)
	if !forward {
		flags |= evtQueryReverseDirection
	}
	// LazyProc.Call keeps the pointed-to values alive for the call.
	query, _, callErr := procEvtQuery.Call(0, uintptr(unsafe.Pointer(channelPtr)), uintptr(unsafe.Pointer(xpathPtr)), flags)
	if query == 0 {
		return nil, fmt.Errorf("EvtQuery %s: %w", channel, callErr)
	}
	defer evtClose(query)

	var events []eventLine
	for len(events) < limit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var handles [evtNextBatch]uintptr
		var returned uint32
		ok, _, callErr := procEvtNext.Call(query, uintptr(min(evtNextBatch, limit-len(events))), uintptr(unsafe.Pointer(&handles[0])), evtNextTimeoutMs, 0, uintptr(unsafe.Pointer(&returned)))
		if ok == 0 {
			if errors.Is(callErr, windows.ERROR_NO_MORE_ITEMS) {
				break
			}
			return nil, fmt.Errorf("EvtNext %s: %w", channel, callErr)
		}
		for i, handle := range handles[:returned] {
			event, err := renderEvent(handle)
			evtClose(handle)
			if err != nil {
				// Every handle EvtNext returned must be closed, including the unprocessed ones.
				for _, rest := range handles[i+1 : returned] {
					evtClose(rest)
				}
				return nil, err
			}
			event.Channel = channel
			if skip != nil && skip(event) {
				continue
			}
			events = append(events, event)
		}
	}
	return events, nil
}

func renderEvent(handle uintptr) (eventLine, error) {
	xmlText, err := renderEventXML(handle)
	if err != nil {
		return eventLine{}, err
	}
	return formatEventXML(xmlText)
}

// renderEventXML renders one event handle as an XML string.
func renderEventXML(event uintptr) (string, error) {
	var used, props uint32
	// The first call reports the needed buffer size in bytes.
	procEvtRend.Call(0, event, evtRenderEventXML, 0, 0, uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
	if used == 0 {
		return "", errors.New("EvtRender reported an empty buffer size")
	}
	buf := make([]uint16, (used+1)/2)
	ok, _, callErr := procEvtRend.Call(0, event, evtRenderEventXML, uintptr(used), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props)))
	if ok == 0 {
		return "", fmt.Errorf("EvtRender: %w", callErr)
	}
	return syscall.UTF16ToString(buf), nil
}
