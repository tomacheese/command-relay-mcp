package agent

import (
	"reflect"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

func strp(s string) *string { return &s }

func wantInvalid(t *testing.T, name string, err *proto.RPCError, msg string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: accepted, want invalid_request: %q", name, msg)
		return
	}
	if err.Code != proto.ErrInvalidRequest || err.Message != msg {
		t.Errorf("%s: error = %s: %q, want invalid_request: %q", name, err.Code, err.Message, msg)
	}
}

func TestNormalizeWindowListParams(t *testing.T) {
	got, err := normalizeWindowListParams(proto.WindowListParams{})
	if err != nil || got.Limit != 100 {
		t.Fatalf("defaults = %+v, %v; want limit 100", got, err)
	}
	if got, err := normalizeWindowListParams(proto.WindowListParams{Limit: 200}); err != nil || got.Limit != 200 {
		t.Fatalf("limit 200 = %+v, %v", got, err)
	}
	_, err = normalizeWindowListParams(proto.WindowListParams{Limit: 201})
	wantInvalid(t, "limit 201", err, "limit must be 1 to 200, got 201")
	_, err = normalizeWindowListParams(proto.WindowListParams{Limit: -1})
	wantInvalid(t, "limit -1", err, "limit must be 1 to 200, got -1")
	_, err = normalizeWindowListParams(proto.WindowListParams{Process: strings.Repeat("p", 257)})
	wantInvalid(t, "long process", err, "process filter is 257 bytes, above the 256 byte limit")
	_, err = normalizeWindowListParams(proto.WindowListParams{Title: strings.Repeat("t", 257)})
	wantInvalid(t, "long title", err, "title filter is 257 bytes, above the 256 byte limit")
}

func TestNormalizeWindowFocusParams(t *testing.T) {
	for _, p := range []proto.WindowFocusParams{{Window: 5}, {Process: "notepad"}, {Title: "x"}, {Process: "a", Title: "b"}} {
		if _, err := normalizeWindowFocusParams(p); err != nil {
			t.Errorf("%+v rejected: %v", p, err)
		}
	}
	_, err := normalizeWindowFocusParams(proto.WindowFocusParams{})
	wantInvalid(t, "empty", err, "window or at least one of process and title is required")
	_, err = normalizeWindowFocusParams(proto.WindowFocusParams{Window: 5, Title: "x"})
	wantInvalid(t, "both", err, "window and the process/title filters are mutually exclusive")
}

func TestNormalizeKeyboardParams(t *testing.T) {
	actions, err := normalizeKeyboardParams(proto.KeyboardSendParams{Window: 9, Steps: []proto.KeyboardStep{
		{Text: strp("a\U0001F600")}, {Key: strp("Ctrl+S")}, {Key: strp("Enter")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []keyAction{
		{Text: []uint16{'a', 0xD83D, 0xDE00}},
		{Mods: []modifier{modCtrl}, Key: keyInfo{VK: 'S'}},
		{Key: keyInfo{VK: 0x0D}},
	}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("actions = %+v, want %+v", actions, want)
	}
}

func TestNormalizeKeyboardParamsRejects(t *testing.T) {
	long := strings.Repeat("a", 4097)
	cases := []struct {
		name string
		p    proto.KeyboardSendParams
		msg  string
	}{
		{"no window", proto.KeyboardSendParams{Steps: []proto.KeyboardStep{{Key: strp("A")}}}, "window is required"},
		{"no steps", proto.KeyboardSendParams{Window: 1}, "steps must have 1 to 64 entries, got 0"},
		{"too many steps", proto.KeyboardSendParams{Window: 1, Steps: make([]proto.KeyboardStep, 65)}, "steps must have 1 to 64 entries, got 65"},
		{"neither", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{{}}}, "step 0 must have exactly one of text and key"},
		{"both", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{{Key: strp("A")}, {Text: strp("a"), Key: strp("A")}}}, "step 1 must have exactly one of text and key"},
		{"empty text", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{{Text: strp("")}}}, "step 0 text is empty"},
		{"unknown key", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{{Key: strp("Meta+A")}}}, `step 0: unknown key "Meta" in key chord "Meta+A"`},
		{"long text", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{{Text: &long}}}, "step 0 text is 4097 UTF-16 units, above the 4096 limit"},
		{"total", proto.KeyboardSendParams{Window: 1, Steps: []proto.KeyboardStep{
			{Text: strp(strings.Repeat("a", 4096))}, {Text: strp(strings.Repeat("a", 4096))},
			{Text: strp(strings.Repeat("a", 4096))}, {Text: strp(strings.Repeat("a", 4096))}, {Text: strp("a")},
		}}, "text steps total more than 16384 UTF-16 units"},
	}
	for _, c := range cases {
		_, err := normalizeKeyboardParams(c.p)
		wantInvalid(t, c.name, err, c.msg)
	}
}

func TestNormalizeMouseParams(t *testing.T) {
	got, err := normalizeMouseParams(proto.MouseClickParams{Window: 3, X: 0, Y: 4})
	want := proto.MouseClickParams{Window: 3, X: 0, Y: 4, Button: "left", Clicks: 1}
	if err != nil || got != want {
		t.Fatalf("defaults = %+v, %v; want %+v", got, err, want)
	}
	_, err = normalizeMouseParams(proto.MouseClickParams{X: 1})
	wantInvalid(t, "no window", err, "window is required")
	_, err = normalizeMouseParams(proto.MouseClickParams{Window: 3, X: -1})
	wantInvalid(t, "negative", err, "x and y are relative to the window's top-left corner and must not be negative, got -1, 0")
	_, err = normalizeMouseParams(proto.MouseClickParams{Window: 3, Button: "back"})
	wantInvalid(t, "button", err, `button must be "left", "right" or "middle", got "back"`)
	_, err = normalizeMouseParams(proto.MouseClickParams{Window: 3, Clicks: 3})
	wantInvalid(t, "clicks", err, "clicks must be 1 or 2, got 3")
}

func TestChunkTextNeverSplitsASurrogatePair(t *testing.T) {
	units := []uint16{'a', 'b', 'c', 0xD83D, 0xDE00, 'd'}
	got := chunkText(units, 4)
	want := [][]uint16{{'a', 'b', 'c'}, {0xD83D, 0xDE00, 'd'}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chunks = %v, want %v", got, want)
	}
	if got := chunkText(make([]uint16, 33), 16); len(got) != 3 || len(got[0]) != 16 || len(got[2]) != 1 {
		t.Fatalf("33 units in chunks of 16 = %d chunks", len(got))
	}
	if got := chunkText(nil, 16); len(got) != 0 {
		t.Fatalf("no units = %v", got)
	}
}

func TestFilterWindowsAndResolveUnique(t *testing.T) {
	ws := []proto.Window{
		{Handle: 1, Process: "notepad.exe", Title: "a.txt - Notepad"},
		{Handle: 2, Process: "notepad.exe", Title: "b.txt - Notepad"},
		{Handle: 3, Process: "calc.exe", Title: "Calculator"},
	}
	if got := filterWindows(ws, "NOTEPAD", ""); len(got) != 2 {
		t.Fatalf("process filter matched %d windows, want 2", len(got))
	}
	one, err := resolveUnique(filterWindows(ws, "notepad", "B.TXT"))
	if err != nil || one.Handle != 2 {
		t.Fatalf("unique = %+v, %v; want handle 2", one, err)
	}
	_, err = resolveUnique(filterWindows(ws, "notepad", ""))
	if err == nil || err.Code != proto.ErrAmbiguousWindow || err.Message != "2 windows match the filters (handles 1, 2): refine process or title, or pass a handle from window_list" {
		t.Fatalf("ambiguous = %+v", err)
	}
	_, err = resolveUnique(filterWindows(ws, "paint", ""))
	if err == nil || err.Code != proto.ErrWindowNotFound || err.Message != "no visible window matches the process and title filters" {
		t.Fatalf("not found = %+v", err)
	}
}
