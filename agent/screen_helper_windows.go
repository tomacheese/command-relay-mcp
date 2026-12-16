//go:build windows

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"command-relay-mcp/internal/proto"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	shcore = windows.NewLazySystemDLL("shcore.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop              = user32.NewProc("SetThreadDesktop")
	procGetThreadDesktop              = user32.NewProc("GetThreadDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procCreateCompatibleDC            = gdi32.NewProc("CreateCompatibleDC")
	procCreateDIBSection              = gdi32.NewProc("CreateDIBSection")
	procSelectObject                  = gdi32.NewProc("SelectObject")
	procBitBlt                        = gdi32.NewProc("BitBlt")
	procDeleteObject                  = gdi32.NewProc("DeleteObject")
	procDeleteDC                      = gdi32.NewProc("DeleteDC")
	procGetDpiForMonitor              = shcore.NewProc("GetDpiForMonitor")
)

const (
	dpiAwarenessPerMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	desktopReadWriteObjects  = 0x0001 | 0x0080
	// desktopInputObjects adds DESKTOP_JOURNALPLAYBACK, which SendInput needs:
	// without it the call fails with access denied.
	desktopInputObjects = desktopReadWriteObjects | 0x0020
	monitorInfoPrimary  = 1
	srcCopy             = 0x00CC0020
	captureBlt          = 0x40000000
	// screenHelperDeadline ends an orphaned helper if the Agent that
	// launched it died before reading the result.
	screenHelperDeadline = 25 * time.Second
)

type rect struct{ Left, Top, Right, Bottom int32 }

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

type bitmapInfoHeader struct {
	Size          uint32
	Width, Height int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

// RunScreenHelper is the entry point of the hidden capture helper: args is
// os.Args[1:], starting with ScreenHelperArg. It writes one
// screenHelperEnvelope to stdout and returns the process exit code, which is
// 0 whenever a result or a typed error was written.
func RunScreenHelper(args []string) int {
	time.AfterFunc(screenHelperDeadline, func() { os.Exit(3) })
	env := screenHelperEnvelope{}
	res, err := captureForHelper(args)
	if err != nil {
		e := screenHelperErrorFor(err)
		env.Error = &e
	} else {
		env.Result = &res
	}
	if err := json.NewEncoder(os.Stdout).Encode(env); err != nil {
		return 2
	}
	return 0
}

var (
	dpiAwarenessOnce sync.Once
	dpiAwarenessErr  error
)

// setDpiAwareness is process-wide and a resident helper captures many times,
// so the first outcome is kept instead of setting it again per capture.
func setDpiAwareness() error {
	dpiAwarenessOnce.Do(func() {
		if err := procSetProcessDpiAwarenessContext.Find(); err != nil {
			dpiAwarenessErr = fmt.Errorf("per-monitor DPI awareness is not available: %w", err)
			return
		}
		if r, _, callErr := procSetProcessDpiAwarenessContext.Call(dpiAwarenessPerMonitorV2); r == 0 {
			dpiAwarenessErr = fmt.Errorf("SetProcessDpiAwarenessContext: %w", callErr)
		}
	})
	return dpiAwarenessErr
}

func captureForHelper(args []string) (proto.ScreenCaptureResult, error) {
	p, stage, err := parseScreenHelperArgs(args)
	if err != nil {
		return proto.ScreenCaptureResult{}, &proto.RPCError{Code: proto.ErrInvalidRequest, Message: err.Error()}
	}
	return captureScreenStage(p, stage)
}

// captureScreenStage grabs one monitor with the calling OS thread locked and
// never unlocked: the thread desktop is per thread, and the runtime discards a
// thread that stays locked when its goroutine ends, so the next capture gets a
// fresh thread that has no desktop attached yet.
func captureScreenStage(p screenParams, stage string) (proto.ScreenCaptureResult, error) {
	// Without this a scaled display silently yields a cropped top-left region.
	if err := setDpiAwareness(); err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	var res proto.ScreenCaptureResult
	err := withInputDesktop(stage, desktopReadWriteObjects, func() (err error) {
		res, err = captureOnDesktop(p, stage)
		return err
	})
	return res, err
}

// withInputDesktop runs fn on the calling OS thread with the desktop that
// currently receives input attached with the given access rights, with the thread locked and never
// unlocked: the thread desktop is per thread, and the runtime discards a
// thread that stays locked when its goroutine ends, so the next call gets a
// fresh thread that has no desktop attached yet. With a user token it fails
// with errSecureDesktopActive while the secure desktop is showing.
func withInputDesktop(stage string, access uintptr, fn func() error) error {
	runtime.LockOSThread()
	original, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
	desktop, err := attachInputDesktop(stage, access)
	if err != nil {
		return err
	}
	// CloseDesktop fails while the thread still uses the desktop, which would
	// leak one handle per call in the long-lived resident helper.
	defer func() {
		if original != 0 {
			procSetThreadDesktop.Call(original)
		}
		procCloseDesktop.Call(desktop)
	}()
	return fn()
}

func captureOnDesktop(p screenParams, stage string) (proto.ScreenCaptureResult, error) {
	monitors, err := enumerateMonitors()
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	raw := make([]proto.ScreenMonitor, len(monitors))
	for i, m := range monitors {
		raw[i] = m.ScreenMonitor
	}
	ordered := orderMonitors(raw)
	selected, rpcErr := selectMonitor(ordered, p.Monitor)
	if rpcErr != nil {
		return proto.ScreenCaptureResult{}, rpcErr
	}
	var dpi int
	for _, m := range monitors {
		if m.Left == selected.Left && m.Top == selected.Top {
			dpi = m.dpiScale
		}
	}

	img, err := grabRect(selected.Left, selected.Top, selected.Width, selected.Height)
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	scaled := downscale(img, p.MaxWidth)
	data, err := encodeScreen(scaled, p.Format, p.Quality)
	if err != nil {
		return proto.ScreenCaptureResult{}, err
	}
	var session uint32
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session)
	desktopName := proto.ScreenDesktopDefault
	if stage == screenStageSystem {
		desktopName = proto.ScreenDesktopSecure
	}
	return proto.ScreenCaptureResult{
		Format: p.Format, MimeType: screenMimeType(p.Format), Desktop: desktopName, SessionID: session,
		Monitor: selected, Monitors: ordered, DPIScalePercent: dpi,
		OriginalWidth: selected.Width, OriginalHeight: selected.Height,
		Width: scaled.Bounds().Dx(), Height: scaled.Bounds().Dy(), Bytes: len(data), Data: data,
	}, nil
}

// attachInputDesktop makes the desktop that currently receives input the
// calling thread's desktop. With a user token it is denied while the secure
// desktop is showing, which is reported as errSecureDesktopActive.
func attachInputDesktop(stage string, access uintptr) (uintptr, error) {
	h, _, callErr := procOpenInputDesktop.Call(0, 0, access)
	if h == 0 {
		if stage == screenStageUser && errors.Is(callErr, windows.ERROR_ACCESS_DENIED) {
			return 0, errSecureDesktopActive
		}
		return 0, fmt.Errorf("OpenInputDesktop: %w", callErr)
	}
	if r, _, callErr := procSetThreadDesktop.Call(h); r == 0 {
		procCloseDesktop.Call(h)
		return 0, fmt.Errorf("SetThreadDesktop: %w", callErr)
	}
	return h, nil
}

type monitorEntry struct {
	proto.ScreenMonitor
	dpiScale int
}

// monitorMu guards monitorsFound for monitorEnumCallback, which is created once
// because the Go runtime never frees a syscall.NewCallback slot.
var (
	monitorMu           sync.Mutex
	monitorsFound       []monitorEntry
	monitorEnumCallback = syscall.NewCallback(func(hmon, hdc, rc, data uintptr) uintptr {
		info := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
		if r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&info))); r == 0 {
			return 1
		}
		scale := 100
		var dpiX, dpiY uint32
		if hr, _, _ := procGetDpiForMonitor.Call(hmon, 0, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY))); hr == 0 && dpiX != 0 {
			scale = int(dpiX) * 100 / 96
		}
		monitorsFound = append(monitorsFound, monitorEntry{
			ScreenMonitor: proto.ScreenMonitor{
				Primary: info.Flags&monitorInfoPrimary != 0,
				Left:    int(info.Monitor.Left), Top: int(info.Monitor.Top),
				Width: int(info.Monitor.Right - info.Monitor.Left), Height: int(info.Monitor.Bottom - info.Monitor.Top),
			},
			dpiScale: scale,
		})
		return 1
	})
)

func enumerateMonitors() ([]monitorEntry, error) {
	monitorMu.Lock()
	defer monitorMu.Unlock()
	monitorsFound = nil
	r, _, callErr := procEnumDisplayMonitors.Call(0, 0, monitorEnumCallback, 0)
	found := monitorsFound
	monitorsFound = nil
	if r == 0 {
		return nil, fmt.Errorf("EnumDisplayMonitors: %w", callErr)
	}
	if len(found) == 0 {
		return nil, errors.New("EnumDisplayMonitors found no monitor")
	}
	return found, nil
}

// grabRect copies a rectangle of the desktop, in physical pixels, into an
// image.
func grabRect(left, top, width, height int) (*image.RGBA, error) {
	screen, _, callErr := procGetDC.Call(0)
	if screen == 0 {
		return nil, fmt.Errorf("GetDC: %w", callErr)
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, callErr := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, fmt.Errorf("CreateCompatibleDC: %w", callErr)
	}
	defer procDeleteDC.Call(mem)

	header := bitmapInfoHeader{Size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), Width: int32(width), Height: -int32(height), Planes: 1, BitCount: 32}
	var bits unsafe.Pointer
	bitmap, _, callErr := procCreateDIBSection.Call(screen, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		return nil, fmt.Errorf("CreateDIBSection: %w", callErr)
	}
	defer procDeleteObject.Call(bitmap)
	previous, _, _ := procSelectObject.Call(mem, bitmap)
	defer procSelectObject.Call(mem, previous)

	if r, _, callErr := procBitBlt.Call(mem, 0, 0, uintptr(width), uintptr(height), screen, uintptr(left), uintptr(top), srcCopy|captureBlt); r == 0 {
		return nil, fmt.Errorf("BitBlt: %w", callErr)
	}
	pixels := unsafe.Slice((*byte)(bits), width*height*4)
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(pixels); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = pixels[i+2], pixels[i+1], pixels[i], 255
	}
	return img, nil
}
