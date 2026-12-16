package agent

import (
	"fmt"
	"strings"
	"unicode/utf16"

	"command-relay-mcp/internal/proto"
)

// keyAction is one validated keyboard step: typed text (Text non-nil) or a
// chord of Mods plus Key.
type keyAction struct {
	Text []uint16
	Mods []modifier
	Key  keyInfo
}

func normalizeWindowListParams(p proto.WindowListParams) (proto.WindowListParams, *proto.RPCError) {
	if err := checkFilters(p.Process, p.Title); err != nil {
		return p, err
	}
	if p.Limit == 0 {
		p.Limit = proto.WindowListDefaultLimit
	}
	if p.Limit < 1 || p.Limit > proto.WindowListMaxLimit {
		return p, invalidScreenParam("limit must be 1 to %d, got %d", proto.WindowListMaxLimit, p.Limit)
	}
	return p, nil
}

func checkFilters(process, title string) *proto.RPCError {
	if len(process) > proto.WindowFilterMaxBytes {
		return invalidScreenParam("process filter is %d bytes, above the %d byte limit", len(process), proto.WindowFilterMaxBytes)
	}
	if len(title) > proto.WindowFilterMaxBytes {
		return invalidScreenParam("title filter is %d bytes, above the %d byte limit", len(title), proto.WindowFilterMaxBytes)
	}
	return nil
}

func normalizeWindowFocusParams(p proto.WindowFocusParams) (proto.WindowFocusParams, *proto.RPCError) {
	filtered := p.Process != "" || p.Title != ""
	switch {
	case p.Window != 0 && filtered:
		return p, invalidScreenParam("window and the process/title filters are mutually exclusive")
	case p.Window == 0 && !filtered:
		return p, invalidScreenParam("window or at least one of process and title is required")
	}
	return p, checkFilters(p.Process, p.Title)
}

func normalizeKeyboardParams(p proto.KeyboardSendParams) ([]keyAction, *proto.RPCError) {
	if p.Window == 0 {
		return nil, invalidScreenParam("window is required")
	}
	if len(p.Steps) < 1 || len(p.Steps) > proto.KeyboardMaxSteps {
		return nil, invalidScreenParam("steps must have 1 to %d entries, got %d", proto.KeyboardMaxSteps, len(p.Steps))
	}
	actions := make([]keyAction, 0, len(p.Steps))
	total := 0
	for i, step := range p.Steps {
		if (step.Text == nil) == (step.Key == nil) {
			return nil, invalidScreenParam("step %d must have exactly one of text and key", i)
		}
		if step.Key != nil {
			mods, key, err := parseChord(*step.Key)
			if err != nil {
				return nil, invalidScreenParam("step %d: %v", i, err)
			}
			actions = append(actions, keyAction{Mods: mods, Key: key})
			continue
		}
		if *step.Text == "" {
			return nil, invalidScreenParam("step %d text is empty", i)
		}
		units := utf16.Encode([]rune(*step.Text))
		if len(units) > proto.KeyboardMaxTextStepUnits {
			return nil, invalidScreenParam("step %d text is %d UTF-16 units, above the %d limit", i, len(units), proto.KeyboardMaxTextStepUnits)
		}
		total += len(units)
		if total > proto.KeyboardMaxTotalTextUnits {
			return nil, invalidScreenParam("text steps total more than %d UTF-16 units", proto.KeyboardMaxTotalTextUnits)
		}
		actions = append(actions, keyAction{Text: units})
	}
	return actions, nil
}

func normalizeMouseParams(p proto.MouseClickParams) (proto.MouseClickParams, *proto.RPCError) {
	if p.Window == 0 {
		return p, invalidScreenParam("window is required")
	}
	if p.X < 0 || p.Y < 0 {
		return p, invalidScreenParam("x and y are relative to the window's top-left corner and must not be negative, got %d, %d", p.X, p.Y)
	}
	switch p.Button {
	case "":
		p.Button = proto.MouseButtonLeft
	case proto.MouseButtonLeft, proto.MouseButtonRight, proto.MouseButtonMiddle:
	default:
		return p, invalidScreenParam("button must be %q, %q or %q, got %q", proto.MouseButtonLeft, proto.MouseButtonRight, proto.MouseButtonMiddle, p.Button)
	}
	if p.Clicks == 0 {
		p.Clicks = 1
	}
	if p.Clicks != 1 && p.Clicks != 2 {
		return p, invalidScreenParam("clicks must be 1 or 2, got %d", p.Clicks)
	}
	return p, nil
}

// chunkText splits units into pieces of at most n, never between the two
// halves of a surrogate pair.
func chunkText(units []uint16, n int) [][]uint16 {
	var chunks [][]uint16
	for len(units) > 0 {
		end := min(n, len(units))
		if end < len(units) && utf16.IsSurrogate(rune(units[end-1])) && units[end-1] < 0xDC00 {
			end--
		}
		chunks = append(chunks, units[:end])
		units = units[end:]
	}
	return chunks
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

func filterWindows(windows []proto.Window, process, title string) []proto.Window {
	var out []proto.Window
	for _, w := range windows {
		if containsFold(w.Process, process) && containsFold(w.Title, title) {
			out = append(out, w)
		}
	}
	return out
}

// resolveUnique picks the one window a focus filter names; with several
// matches it never chooses.
func resolveUnique(matches []proto.Window) (proto.Window, *proto.RPCError) {
	switch len(matches) {
	case 0:
		return proto.Window{}, &proto.RPCError{Code: proto.ErrWindowNotFound, Message: "no visible window matches the process and title filters"}
	case 1:
		return matches[0], nil
	}
	handles := make([]string, 0, 5)
	for _, w := range matches[:min(5, len(matches))] {
		handles = append(handles, fmt.Sprintf("%d", w.Handle))
	}
	return proto.Window{}, &proto.RPCError{Code: proto.ErrAmbiguousWindow, Message: fmt.Sprintf("%d windows match the filters (handles %s): refine process or title, or pass a handle from window_list", len(matches), strings.Join(handles, ", "))}
}
