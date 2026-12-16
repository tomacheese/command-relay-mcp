//go:build windows

package agent

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

var (
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
	procGetWindowTextW        = user32.NewProc("GetWindowTextW")
	procGetWindowRect         = user32.NewProc("GetWindowRect")
	procIsIconic              = user32.NewProc("IsIconic")
	procIsWindow              = user32.NewProc("IsWindow")
	procShowWindow            = user32.NewProc("ShowWindow")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procBringWindowToTop      = user32.NewProc("BringWindowToTop")
	procAttachThreadInput     = user32.NewProc("AttachThreadInput")
	procSendInput             = user32.NewProc("SendInput")
	procWindowFromPoint       = user32.NewProc("WindowFromPoint")
	procGetAncestor           = user32.NewProc("GetAncestor")
	procSetCursorPos          = user32.NewProc("SetCursorPos")
	procMapVirtualKeyW        = user32.NewProc("MapVirtualKeyW")
	procGetUserObjectInfoW    = user32.NewProc("GetUserObjectInformationW")
)

const (
	dwmwaCloaked             = 14
	dwmwaExtendedFrameBounds = 9
	swRestore                = 9
	gaRoot                   = 2
	inputMouse               = 0
	inputKeyboard            = 1
	keyeventfExtendedKey     = 0x1
	keyeventfKeyUp           = 0x2
	keyeventfUnicode         = 0x4
	mouseeventfLeftDown      = 0x2
	mouseeventfLeftUp        = 0x4
	mouseeventfRightDown     = 0x8
	mouseeventfRightUp       = 0x10
	mouseeventfMiddleDown    = 0x20
	mouseeventfMiddleUp      = 0x40
	mapvkVKToVSC             = 0
	uoiName                  = 2
	focusPollInterval        = 25 * time.Millisecond
	focusPollBudget          = 750 * time.Millisecond
	processQueryLimitedInfo  = windows.PROCESS_QUERY_LIMITED_INFORMATION
	mandatoryLabelRIDMedium  = 0x2000
	imageNameBufferUnits     = 1024
	windowTitleBufferUnits   = 1024
	enumWindowsContinue      = 1
	windowListScanCap        = 4096
)

// inputRecord is the INPUT structure. U is sized as MOUSEINPUT, the largest
// member; keybdInputRaw is written over it.
type inputRecord struct {
	Type uint32
	U    mouseInputRaw
}

type mouseInputRaw struct {
	DX, DY    int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInputRaw struct {
	VK        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

func keyRecord(vk, scan uint16, flags uint32) inputRecord {
	var r inputRecord
	r.Type = inputKeyboard
	*(*keybdInputRaw)(unsafe.Pointer(&r.U)) = keybdInputRaw{VK: vk, Scan: scan, Flags: flags}
	return r
}

func mouseRecord(flags uint32) inputRecord {
	return inputRecord{Type: inputMouse, U: mouseInputRaw{Flags: flags}}
}

func sendInputRecords(records []inputRecord) error {
	if len(records) == 0 {
		return nil
	}
	n, _, callErr := procSendInput.Call(uintptr(len(records)), uintptr(unsafe.Pointer(&records[0])), unsafe.Sizeof(records[0]))
	if int(n) != len(records) {
		// A UIPI drop leaves GetLastError at 0.
		if callErr == syscall.Errno(0) {
			return fmt.Errorf("SendInput inserted %d of %d events", n, len(records))
		}
		return fmt.Errorf("SendInput inserted %d of %d events: %w", n, len(records), callErr)
	}
	return nil
}

func keyEvents(k keyInfo, up bool) inputRecord {
	flags := uint32(0)
	if k.Extended {
		flags |= keyeventfExtendedKey
	}
	if up {
		flags |= keyeventfKeyUp
	}
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(k.VK), mapvkVKToVSC)
	return keyRecord(k.VK, uint16(scan), flags)
}

var mouseButtonFlags = map[string][2]uint32{
	proto.MouseButtonLeft:   {mouseeventfLeftDown, mouseeventfLeftUp},
	proto.MouseButtonRight:  {mouseeventfRightDown, mouseeventfRightUp},
	proto.MouseButtonMiddle: {mouseeventfMiddleDown, mouseeventfMiddleUp},
}

func windowsInputBackend() inputBackend {
	return inputBackend{
		Foreground: func() uint64 { return uint64(windows.GetForegroundWindow()) },
		WindowAt:   rootWindowAt,
		WindowRect: func(h uint64) (proto.WindowRect, bool) { return windowRect(windows.HWND(h)) },
		TypeUnits: func(units []uint16) error {
			records := make([]inputRecord, 0, 2*len(units))
			for _, u := range units {
				records = append(records, keyRecord(0, u, keyeventfUnicode), keyRecord(0, u, keyeventfUnicode|keyeventfKeyUp))
			}
			return sendInputRecords(records)
		},
		KeyDown:    func(k keyInfo) error { return sendInputRecords([]inputRecord{keyEvents(k, false)}) },
		KeyUp:      func(k keyInfo) error { return sendInputRecords([]inputRecord{keyEvents(k, true)}) },
		MoveCursor: setCursorPos,
		Button: func(button string, down bool) error {
			flags := mouseButtonFlags[button]
			f := flags[1]
			if down {
				f = flags[0]
			}
			return sendInputRecords([]inputRecord{mouseRecord(f)})
		},
		Now: time.Now,
	}
}

func setCursorPos(x, y int) error {
	if r, _, callErr := procSetCursorPos.Call(uintptr(int32(x)), uintptr(int32(y))); r == 0 {
		return fmt.Errorf("SetCursorPos: %w", callErr)
	}
	return nil
}

func rootWindowAt(x, y int) uint64 {
	// POINT is passed by value, packed into one register on amd64.
	pt := uintptr(uint32(int32(x))) | uintptr(uint32(int32(y)))<<32
	h, _, _ := procWindowFromPoint.Call(pt)
	if h == 0 {
		return 0
	}
	root, _, _ := procGetAncestor.Call(h, gaRoot)
	return uint64(root)
}

// windowRect is the visible frame, which is what a screenshot shows; the
// window rectangle also counts the invisible resize borders.
func windowRect(h windows.HWND) (proto.WindowRect, bool) {
	if r, _, _ := procIsWindow.Call(uintptr(h)); r == 0 {
		return proto.WindowRect{}, false
	}
	var rc rect
	hr, _, _ := procDwmGetWindowAttribute.Call(uintptr(h), dwmwaExtendedFrameBounds, uintptr(unsafe.Pointer(&rc)), unsafe.Sizeof(rc))
	if hr != 0 {
		if r, _, _ := procGetWindowRect.Call(uintptr(h), uintptr(unsafe.Pointer(&rc))); r == 0 {
			return proto.WindowRect{}, false
		}
	}
	return proto.WindowRect{Left: int(rc.Left), Top: int(rc.Top), Width: int(rc.Right - rc.Left), Height: int(rc.Bottom - rc.Top)}, true
}

func windowTitle(h windows.HWND) string {
	buf := make([]uint16, windowTitleBufferUnits)
	n, _, _ := procGetWindowTextW.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return cutTitle(windows.UTF16ToString(buf[:n]))
}

// cutTitle limits a title to proto.WindowTitleMaxBytes without splitting a
// rune.
func cutTitle(s string) string {
	if len(s) <= proto.WindowTitleMaxBytes {
		return s
	}
	cut := proto.WindowTitleMaxBytes
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

func isCloaked(h windows.HWND) bool {
	var cloaked uint32
	hr, _, _ := procDwmGetWindowAttribute.Call(uintptr(h), dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	return hr == 0 && cloaked != 0
}

func isMinimized(h windows.HWND) bool {
	r, _, _ := procIsIconic.Call(uintptr(h))
	return r != 0
}

// processImagePath returns the full executable path of pid.
func processImagePath(pid uint32) (string, error) {
	proc, err := windows.OpenProcess(processQueryLimitedInfo, false, pid)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(proc)
	buf := make([]uint16, imageNameBufferUnits)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(proc, 0, &buf[0], &size); err != nil {
		return "", err
	}
	return windows.UTF16ToString(buf[:size]), nil
}

// processName returns the executable base name of pid, or "" when the process
// cannot be opened.
func processName(pid uint32) string {
	path, err := processImagePath(pid)
	if err != nil {
		return ""
	}
	return filepath.Base(path)
}

// integrityRID is the mandatory label RID of a process token. A process whose
// token cannot be read from here is of higher integrity than this helper.
func integrityRID(proc windows.Handle) (uint32, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &token); err != nil {
		return 0, err
	}
	defer token.Close()
	var size uint32
	windows.GetTokenInformation(token, windows.TokenIntegrityLevel, nil, 0, &size)
	if size == 0 {
		return 0, errors.New("empty integrity level")
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], size, &size); err != nil {
		return 0, err
	}
	label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	sid := label.Label.Sid
	return sid.SubAuthority(uint32(sid.SubAuthorityCount()) - 1), nil
}

// outranksHelper reports whether the process pid runs at a higher integrity
// level than this helper, so UIPI would drop input sent to its windows.
func outranksHelper(pid uint32) bool {
	own, err := integrityRID(windows.CurrentProcess())
	if err != nil {
		return false
	}
	proc, err := windows.OpenProcess(processQueryLimitedInfo, false, pid)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	defer windows.CloseHandle(proc)
	rid, err := integrityRID(proc)
	if err != nil {
		return errors.Is(err, windows.ERROR_ACCESS_DENIED)
	}
	return rid > own
}

func describeWindow(h windows.HWND, foreground windows.HWND) (proto.Window, bool) {
	rc, ok := windowRect(h)
	if !ok {
		return proto.Window{}, false
	}
	var pid uint32
	windows.GetWindowThreadProcessId(h, &pid)
	return proto.Window{
		Handle: uint64(h), PID: pid, Process: processName(pid), Title: windowTitle(h), Rect: rc,
		Minimized: isMinimized(h), Foreground: h == foreground, Elevated: outranksHelper(pid),
	}, true
}

// listState is the enumeration state shared with enumWindowsCallback. The Go
// runtime never frees a syscall.NewCallback slot and has only about 2000, so
// the callback is created once and reads its state from here under listMu.
var (
	listMu    sync.Mutex
	listState struct {
		foreground windows.HWND
		out        []proto.Window
		seen       int
	}
	enumWindowsCallback = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		listState.seen++
		h := windows.HWND(hwnd)
		if listState.seen > windowListScanCap {
			return 0
		}
		if !windows.IsWindowVisible(h) || isCloaked(h) || windowTitle(h) == "" {
			return enumWindowsContinue
		}
		if w, ok := describeWindow(h, listState.foreground); ok {
			listState.out = append(listState.out, w)
		}
		return enumWindowsContinue
	})
)

// listWindows returns the visible, uncloaked, titled top-level windows of the
// attached desktop.
func listWindows() ([]proto.Window, windows.HWND, error) {
	listMu.Lock()
	defer listMu.Unlock()
	foreground := windows.GetForegroundWindow()
	listState.foreground, listState.out, listState.seen = foreground, nil, 0
	err := windows.EnumWindows(enumWindowsCallback, nil)
	out, seen := listState.out, listState.seen
	listState.out = nil
	if err != nil && seen <= windowListScanCap {
		return nil, 0, fmt.Errorf("EnumWindows: %w", err)
	}
	return out, foreground, nil
}

// findWindow describes handle when it is a visible top-level window.
func findWindow(handle uint64) (proto.Window, *proto.RPCError) {
	h := windows.HWND(handle)
	if r, _, _ := procIsWindow.Call(uintptr(h)); r == 0 || !windows.IsWindowVisible(h) || isCloaked(h) {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: fmt.Sprintf("window %d does not exist or is not a visible top-level window", handle)}
	}
	if root, _, _ := procGetAncestor.Call(uintptr(h), gaRoot); uint64(root) != handle {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: fmt.Sprintf("window %d is not a top-level window", handle)}
	}
	w, ok := describeWindow(h, windows.GetForegroundWindow())
	if !ok {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: fmt.Sprintf("window %d no longer exists", handle)}
	}
	return w, nil
}

// focusWindow brings h to the foreground and trusts only a re-read of the
// foreground window, never the return value of SetForegroundWindow.
func focusWindow(w proto.Window) (proto.Window, error) {
	h := windows.HWND(w.Handle)
	if w.Minimized {
		procShowWindow.Call(uintptr(h), swRestore)
	}
	if windows.GetForegroundWindow() != h {
		procSetForegroundWindow.Call(uintptr(h))
		if !waitForeground(h) {
			attachAndForeground(h)
			waitForeground(h)
		}
	}
	if windows.GetForegroundWindow() != h {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrFocusFailed, Message: fmt.Sprintf("window %d did not become the foreground window: Windows refused the focus change or another window took it back", w.Handle)}
	}
	got, ok := describeWindow(h, h)
	if !ok {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: fmt.Sprintf("window %d no longer exists", w.Handle)}
	}
	return got, nil
}

func waitForeground(h windows.HWND) bool {
	deadline := time.Now().Add(focusPollBudget)
	for time.Now().Before(deadline) {
		if windows.GetForegroundWindow() == h {
			return true
		}
		time.Sleep(focusPollInterval)
	}
	return windows.GetForegroundWindow() == h
}

// attachAndForeground borrows the input queue of the current foreground
// thread, which Windows treats as permission to change the foreground.
func attachAndForeground(h windows.HWND) {
	fg := windows.GetForegroundWindow()
	if fg == 0 {
		return
	}
	var pid uint32
	fgThread, _ := windows.GetWindowThreadProcessId(fg, &pid)
	self := windows.GetCurrentThreadId()
	if fgThread == 0 || fgThread == self {
		return
	}
	if r, _, _ := procAttachThreadInput.Call(uintptr(self), uintptr(fgThread), 1); r == 0 {
		return
	}
	defer procAttachThreadInput.Call(uintptr(self), uintptr(fgThread), 0)
	procBringWindowToTop.Call(uintptr(h))
	procSetForegroundWindow.Call(uintptr(h))
}

// execInput runs one validated input operation on the attached input desktop.
func execInput(req helperRequest, deadline time.Time) (any, error) {
	switch req.Op {
	case helperOpWindowList:
		list, foreground, err := listWindows()
		if err != nil {
			return nil, inputFailed("%v", err)
		}
		matches := filterWindows(list, req.List.Process, req.List.Title)
		if len(matches) > req.List.Limit {
			matches = matches[:req.List.Limit]
		}
		if matches == nil {
			matches = []proto.Window{}
		}
		return proto.WindowListResult{Foreground: uint64(foreground), Windows: matches}, nil
	case helperOpWindowFocus:
		target, err := resolveFocusTarget(req.Focus)
		if err != nil {
			return nil, err
		}
		return focusWindow(target)
	case helperOpKeyboardSend:
		w, err := requireInputTarget(req.Keyboard.Window)
		if err != nil {
			return nil, err
		}
		return sendKeys(windowsInputBackend(), w.Handle, req.Keyboard.Actions, deadline)
	case helperOpMouseClick:
		w, err := requireInputTarget(req.Mouse.Window)
		if err != nil {
			return nil, err
		}
		return clickWindow(windowsInputBackend(), w.Handle, req.Mouse)
	}
	return nil, inputFailed("unknown helper operation %q", req.Op)
}

func resolveFocusTarget(p proto.WindowFocusParams) (proto.Window, error) {
	if p.Window != 0 {
		w, rpcErr := findWindow(p.Window)
		if rpcErr != nil {
			return proto.Window{}, rpcErr
		}
		return w, nil
	}
	list, _, err := listWindows()
	if err != nil {
		return proto.Window{}, inputFailed("%v", err)
	}
	w, rpcErr := resolveUnique(filterWindows(list, p.Process, p.Title))
	if rpcErr != nil {
		return proto.Window{}, rpcErr
	}
	return w, nil
}

// requireInputTarget is the pre-send resolution: the window must exist and
// must not outrank the helper.
func requireInputTarget(handle uint64) (proto.Window, error) {
	w, rpcErr := findWindow(handle)
	if rpcErr != nil {
		return proto.Window{}, rpcErr
	}
	if w.Elevated {
		return proto.Window{}, &proto.RPCError{Code: proto.ErrTargetElevated, Message: fmt.Sprintf("window %d (%s) runs at a higher integrity level than the helper, so Windows would drop the input: nothing was sent", handle, w.Process)}
	}
	return w, nil
}

// runInputOnDesktop executes req on the desktop that receives input. The
// secure desktop is reported as errSecureDesktopActive with nothing sent.
func runInputOnDesktop(req helperRequest, deadline time.Time) (any, error) {
	if err := setDpiAwareness(); err != nil {
		return nil, inputFailed("%v", err)
	}
	var res any
	err := withInputDesktop(screenStageUser, desktopInputObjects, func() (err error) {
		name, err := threadDesktopName()
		if err != nil {
			return inputFailed("%v", err)
		}
		if err := requireDefaultDesktop(name); err != nil {
			return err
		}
		res, err = execInput(req, deadline)
		return err
	})
	return res, err
}

// threadDesktopName is the name of the desktop attached to the calling thread.
func threadDesktopName() (string, error) {
	desktop, _, callErr := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	if desktop == 0 {
		return "", fmt.Errorf("GetThreadDesktop: %w", callErr)
	}
	buf := make([]uint16, 256)
	var needed uint32
	if r, _, callErr := procGetUserObjectInfoW.Call(desktop, uoiName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed))); r == 0 {
		return "", fmt.Errorf("GetUserObjectInformation(UOI_NAME): %w", callErr)
	}
	return windows.UTF16ToString(buf), nil
}
