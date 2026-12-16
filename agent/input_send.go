package agent

import (
	"fmt"
	"time"

	"command-relay-mcp/internal/proto"
)

// inputBackend is what the send algorithm needs from the desktop. Tests
// replace it; the Windows implementation wraps the user32 calls.
type inputBackend struct {
	Foreground func() uint64
	// WindowAt is the top-level window under a screen point.
	WindowAt   func(x, y int) uint64
	WindowRect func(handle uint64) (proto.WindowRect, bool)
	TypeUnits  func(units []uint16) error
	KeyDown    func(k keyInfo) error
	KeyUp      func(k keyInfo) error
	MoveCursor func(x, y int) error
	// Button presses or releases one mouse button of the current cursor position.
	Button func(button string, down bool) error
	Now    func() time.Time
}

func targetMismatch(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrTargetMismatch, Message: fmt.Sprintf(format, args...)}
}

func inputFailed(format string, args ...any) *proto.RPCError {
	return &proto.RPCError{Code: proto.ErrInputFailed, Message: fmt.Sprintf(format, args...)}
}

type keySender struct {
	b        inputBackend
	target   uint64
	actions  []keyAction
	deadline time.Time
	steps    int
	units    int
}

func (s *keySender) progress() string {
	return fmt.Sprintf("%d of %d steps and %d units were sent", s.steps, len(s.actions), s.units)
}

// check is the misdelivery guard: it runs immediately before every send.
func (s *keySender) check() *proto.RPCError {
	if s.b.Now().After(s.deadline) {
		return &proto.RPCError{Code: proto.ErrTimeout, Message: "the input deadline passed: " + s.progress()}
	}
	if fg := s.b.Foreground(); fg != s.target {
		return targetMismatch("the foreground window is %d, not the target %d: %s", fg, s.target, s.progress())
	}
	return nil
}

// sendKeys delivers actions to target. Before every text chunk and every
// chord it checks the deadline and that target is the foreground window; on a
// failure it stops, and any modifier it pressed is released. The error says
// how much was sent.
func sendKeys(b inputBackend, target uint64, actions []keyAction, deadline time.Time) (proto.KeyboardSendResult, error) {
	s := &keySender{b: b, target: target, actions: actions, deadline: deadline}
	for i, a := range actions {
		var err error
		if a.Text != nil {
			err = s.typeText(a.Text)
		} else {
			err = s.pressChord(a)
		}
		if err != nil {
			return proto.KeyboardSendResult{}, err
		}
		s.steps = i + 1
	}
	return proto.KeyboardSendResult{StepsSent: s.steps, UnitsSent: s.units}, nil
}

func (s *keySender) typeText(units []uint16) error {
	for _, chunk := range chunkText(units, proto.InputTextChunkUnits) {
		if err := s.check(); err != nil {
			return err
		}
		if err := s.b.TypeUnits(chunk); err != nil {
			return inputFailed("type text: %v: %s", err, s.progress())
		}
		s.units += len(chunk)
	}
	return nil
}

// pressChord checks before the modifiers go down and again right before the
// key itself, so a foreground change in between never delivers the key.
func (s *keySender) pressChord(a keyAction) (err error) {
	if err := s.check(); err != nil {
		return err
	}
	var down []modifier
	defer func() {
		for i := len(down) - 1; i >= 0; i-- {
			if upErr := s.b.KeyUp(modifierKeys[down[i]]); upErr != nil && err == nil {
				err = inputFailed("release a modifier: %v: %s", upErr, s.progress())
			}
		}
	}()
	for _, m := range a.Mods {
		if err := s.b.KeyDown(modifierKeys[m]); err != nil {
			return inputFailed("press a modifier: %v: %s", err, s.progress())
		}
		down = append(down, m)
	}
	if err := s.check(); err != nil {
		return err
	}
	if err := s.b.KeyDown(a.Key); err != nil {
		return inputFailed("press a key: %v: %s", err, s.progress())
	}
	if err := s.b.KeyUp(a.Key); err != nil {
		return inputFailed("release a key: %v: %s", err, s.progress())
	}
	return nil
}

// clickWindow clicks at (x, y) relative to target's top-left corner. It
// refuses unless target is the foreground window and the point belongs to it.
func clickWindow(b inputBackend, target uint64, p proto.MouseClickParams) (proto.MouseClickResult, error) {
	rect, ok := b.WindowRect(target)
	if !ok {
		return proto.MouseClickResult{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: fmt.Sprintf("window %d no longer exists", target)}
	}
	if p.X >= rect.Width || p.Y >= rect.Height {
		return proto.MouseClickResult{}, invalidScreenParam("point (%d, %d) is outside the window, which is %d by %d pixels", p.X, p.Y, rect.Width, rect.Height)
	}
	sx, sy := rect.Left+p.X, rect.Top+p.Y
	if fg := b.Foreground(); fg != target {
		return proto.MouseClickResult{}, targetMismatch("the foreground window is %d, not the target %d: nothing was clicked", fg, target)
	}
	if at := b.WindowAt(sx, sy); at != target {
		return proto.MouseClickResult{}, targetMismatch("the window at screen point (%d, %d) is %d, not the target %d: nothing was clicked", sx, sy, at, target)
	}
	if err := b.MoveCursor(sx, sy); err != nil {
		return proto.MouseClickResult{}, inputFailed("move the pointer: %v", err)
	}
	for i := 0; i < p.Clicks; i++ {
		if err := b.Button(p.Button, true); err != nil {
			return proto.MouseClickResult{}, inputFailed("press the %s button: %v", p.Button, err)
		}
		if err := b.Button(p.Button, false); err != nil {
			return proto.MouseClickResult{}, inputFailed("release the %s button: %v", p.Button, err)
		}
	}
	return proto.MouseClickResult{X: p.X, Y: p.Y, ScreenX: sx, ScreenY: sy}, nil
}
