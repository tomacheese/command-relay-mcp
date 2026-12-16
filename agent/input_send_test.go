package agent

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"command-relay-mcp/internal/proto"
)

// fakeDesktop records every event and lets a test change the foreground
// window after a number of events.
type fakeDesktop struct {
	events     []string
	foreground uint64
	windowAt   uint64
	rect       proto.WindowRect
	rectOK     bool
	now        time.Time
	// afterEvents[n] runs once n events were recorded.
	afterEvents map[int]func(*fakeDesktop)
	failOn      string
}

func newFakeDesktop(target uint64) *fakeDesktop {
	return &fakeDesktop{foreground: target, windowAt: target, rect: proto.WindowRect{Left: 100, Top: 50, Width: 400, Height: 300}, rectOK: true, now: time.Unix(1000, 0)}
}

func (f *fakeDesktop) record(e string) error {
	f.events = append(f.events, e)
	if fn := f.afterEvents[len(f.events)]; fn != nil {
		fn(f)
	}
	if f.failOn == e {
		return errors.New("blocked")
	}
	return nil
}

func (f *fakeDesktop) backend() inputBackend {
	return inputBackend{
		Foreground: func() uint64 { return f.foreground },
		WindowAt:   func(int, int) uint64 { return f.windowAt },
		WindowRect: func(uint64) (proto.WindowRect, bool) { return f.rect, f.rectOK },
		TypeUnits:  func(u []uint16) error { return f.record(fmt.Sprintf("type:%d", len(u))) },
		KeyDown:    func(k keyInfo) error { return f.record(fmt.Sprintf("down:%#x", k.VK)) },
		KeyUp:      func(k keyInfo) error { return f.record(fmt.Sprintf("up:%#x", k.VK)) },
		MoveCursor: func(x, y int) error { return f.record(fmt.Sprintf("move:%d,%d", x, y)) },
		Button:     func(b string, down bool) error { return f.record(fmt.Sprintf("button:%s:%v", b, down)) },
		Now:        func() time.Time { return f.now },
	}
}

func units(n int) []uint16 { return make([]uint16, n) }

func wantRPC(t *testing.T, err error, code, msg string) {
	t.Helper()
	var rpc *proto.RPCError
	if !errors.As(err, &rpc) || rpc.Code != code || rpc.Message != msg {
		t.Fatalf("error = %v, want %s: %q", err, code, msg)
	}
}

func TestSendKeysTypesInChunksAndCountsUnits(t *testing.T) {
	f := newFakeDesktop(7)
	res, err := sendKeys(f.backend(), 7, []keyAction{{Text: units(33)}, {Key: keyInfo{VK: 0x0D}}}, f.now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if res != (proto.KeyboardSendResult{StepsSent: 2, UnitsSent: 33}) {
		t.Fatalf("result = %+v", res)
	}
	want := []string{"type:16", "type:16", "type:1", "down:0xd", "up:0xd"}
	if !reflect.DeepEqual(f.events, want) {
		t.Fatalf("events = %v, want %v", f.events, want)
	}
}

func TestSendKeysSendsNothingWhenTheTargetIsNotInTheForeground(t *testing.T) {
	f := newFakeDesktop(7)
	f.foreground = 9
	_, err := sendKeys(f.backend(), 7, []keyAction{{Text: units(5)}}, f.now.Add(time.Minute))
	wantRPC(t, err, proto.ErrTargetMismatch, "the foreground window is 9, not the target 7: 0 of 1 steps and 0 units were sent")
	if len(f.events) != 0 {
		t.Fatalf("events = %v, want none", f.events)
	}
}

func TestSendKeysStopsWhenTheForegroundChangesMidText(t *testing.T) {
	f := newFakeDesktop(7)
	f.afterEvents = map[int]func(*fakeDesktop){2: func(d *fakeDesktop) { d.foreground = 9 }}
	_, err := sendKeys(f.backend(), 7, []keyAction{{Text: units(40)}, {Key: keyInfo{VK: 0x0D}}}, f.now.Add(time.Minute))
	wantRPC(t, err, proto.ErrTargetMismatch, "the foreground window is 9, not the target 7: 0 of 2 steps and 32 units were sent")
	if want := []string{"type:16", "type:16"}; !reflect.DeepEqual(f.events, want) {
		t.Fatalf("events = %v, want %v", f.events, want)
	}
}

func TestSendKeysReleasesModifiersWhenTheForegroundChangesInsideAChord(t *testing.T) {
	f := newFakeDesktop(7)
	f.afterEvents = map[int]func(*fakeDesktop){2: func(d *fakeDesktop) { d.foreground = 9 }}
	chord := keyAction{Mods: []modifier{modCtrl, modShift}, Key: keyInfo{VK: 'S'}}
	_, err := sendKeys(f.backend(), 7, []keyAction{{Text: units(1)}, chord}, f.now.Add(time.Minute))
	wantRPC(t, err, proto.ErrTargetMismatch, "the foreground window is 9, not the target 7: 1 of 2 steps and 1 units were sent")
	want := []string{"type:1", "down:0xa2", "down:0xa0", "up:0xa0", "up:0xa2"}
	if !reflect.DeepEqual(f.events, want) {
		t.Fatalf("events = %v, want %v (key S must not be pressed, modifiers released in reverse)", f.events, want)
	}
}

func TestSendKeysPressesAChordInOrder(t *testing.T) {
	f := newFakeDesktop(7)
	_, err := sendKeys(f.backend(), 7, []keyAction{{Mods: []modifier{modCtrl, modAlt}, Key: keyInfo{VK: 0x2E, Extended: true}}}, f.now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"down:0xa2", "down:0xa4", "down:0x2e", "up:0x2e", "up:0xa4", "up:0xa2"}
	if !reflect.DeepEqual(f.events, want) {
		t.Fatalf("events = %v, want %v", f.events, want)
	}
}

func TestSendKeysStopsAtTheDeadlineBetweenChunks(t *testing.T) {
	f := newFakeDesktop(7)
	f.afterEvents = map[int]func(*fakeDesktop){1: func(d *fakeDesktop) { d.now = d.now.Add(2 * time.Minute) }}
	_, err := sendKeys(f.backend(), 7, []keyAction{{Text: units(40)}}, f.now.Add(time.Minute))
	wantRPC(t, err, proto.ErrTimeout, "the input deadline passed: 0 of 1 steps and 16 units were sent")
}

func TestSendKeysReleasesModifiersWhenTheKeyPressFails(t *testing.T) {
	f := newFakeDesktop(7)
	f.failOn = "down:0x53"
	_, err := sendKeys(f.backend(), 7, []keyAction{{Mods: []modifier{modCtrl}, Key: keyInfo{VK: 'S'}}}, f.now.Add(time.Minute))
	wantRPC(t, err, proto.ErrInputFailed, "press a key: blocked: 0 of 1 steps and 0 units were sent")
	if got := f.events[len(f.events)-1]; got != "up:0xa2" {
		t.Fatalf("last event = %q, want the Ctrl release; events %v", got, f.events)
	}
}

func TestClickWindowClicksInsideTheTarget(t *testing.T) {
	f := newFakeDesktop(7)
	res, err := clickWindow(f.backend(), 7, proto.MouseClickParams{Window: 7, X: 10, Y: 20, Button: "right", Clicks: 2})
	if err != nil {
		t.Fatal(err)
	}
	if want := (proto.MouseClickResult{X: 10, Y: 20, ScreenX: 110, ScreenY: 70}); res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	want := []string{"move:110,70", "button:right:true", "button:right:false", "button:right:true", "button:right:false"}
	if !reflect.DeepEqual(f.events, want) {
		t.Fatalf("events = %v, want %v", f.events, want)
	}
}

func TestClickWindowRefusals(t *testing.T) {
	click := proto.MouseClickParams{Window: 7, X: 10, Y: 20, Button: "left", Clicks: 1}
	f := newFakeDesktop(7)
	f.foreground = 9
	_, err := clickWindow(f.backend(), 7, click)
	wantRPC(t, err, proto.ErrTargetMismatch, "the foreground window is 9, not the target 7: nothing was clicked")

	f = newFakeDesktop(7)
	f.windowAt = 11
	_, err = clickWindow(f.backend(), 7, click)
	wantRPC(t, err, proto.ErrTargetMismatch, "the window at screen point (110, 70) is 11, not the target 7: nothing was clicked")

	f = newFakeDesktop(7)
	_, err = clickWindow(f.backend(), 7, proto.MouseClickParams{Window: 7, X: 400, Y: 0, Button: "left", Clicks: 1})
	wantRPC(t, err, proto.ErrInvalidRequest, "point (400, 0) is outside the window, which is 400 by 300 pixels")

	f = newFakeDesktop(7)
	f.rectOK = false
	_, err = clickWindow(f.backend(), 7, click)
	wantRPC(t, err, proto.ErrWindowNotFound, "window 7 no longer exists")

	if len(f.events) != 0 {
		t.Fatalf("events = %v, want none", f.events)
	}
}
