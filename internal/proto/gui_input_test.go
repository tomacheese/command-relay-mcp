package proto

import (
	"encoding/json"
	"testing"
)

func marshalString(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestWindowListResultJSONFieldNames(t *testing.T) {
	got := marshalString(t, WindowListResult{Foreground: 66, Windows: []Window{{
		Handle: 66, PID: 12, Process: "notepad.exe", Title: "a - Notepad",
		Rect: WindowRect{Left: 10, Top: 20, Width: 300, Height: 200}, Foreground: true,
	}}})
	want := `{"foreground":66,"windows":[{"handle":66,"pid":12,"process":"notepad.exe","title":"a - Notepad",` +
		`"rect":{"left":10,"top":20,"width":300,"height":200},"minimized":false,"foreground":true,"elevated":false}]}`
	if got != want {
		t.Fatalf("json = %s\nwant   %s", got, want)
	}
}

func TestInputParamsOmitDefaults(t *testing.T) {
	text, key := "hi", "Enter"
	cases := map[string]struct {
		got, want string
	}{
		"window list":  {marshalString(t, WindowListParams{}), `{}`},
		"window focus": {marshalString(t, WindowFocusParams{Window: 5}), `{"window":5}`},
		"keyboard":     {marshalString(t, KeyboardSendParams{Window: 5, Steps: []KeyboardStep{{Text: &text}, {Key: &key}}}), `{"window":5,"steps":[{"text":"hi"},{"key":"Enter"}]}`},
		"mouse":        {marshalString(t, MouseClickParams{Window: 5, X: 1, Y: 0}), `{"window":5,"x":1,"y":0}`},
	}
	for name, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: json = %s, want %s", name, c.got, c.want)
		}
	}
}

func TestInputResultsJSONFieldNames(t *testing.T) {
	if got, want := marshalString(t, KeyboardSendResult{StepsSent: 2, UnitsSent: 7}), `{"steps_sent":2,"units_sent":7}`; got != want {
		t.Errorf("keyboard result = %s, want %s", got, want)
	}
	if got, want := marshalString(t, MouseClickResult{X: 1, Y: 2, ScreenX: 11, ScreenY: 22}), `{"x":1,"y":2,"screen_x":11,"screen_y":22}`; got != want {
		t.Errorf("mouse result = %s, want %s", got, want)
	}
}

func TestInputMethodsMutatingClassification(t *testing.T) {
	for method, want := range map[string]bool{
		MethodWindowList: false, MethodWindowFocus: true, MethodKeyboardSend: true, MethodMouseClick: true,
	} {
		if got := IsMutatingMethod(method); got != want {
			t.Errorf("IsMutatingMethod(%q) = %v, want %v", method, got, want)
		}
	}
}

func TestElevatedFlagIsOmittedUnlessTrue(t *testing.T) {
	key := "Escape"
	cases := map[string]struct {
		got, want string
	}{
		"focus true":    {marshalString(t, WindowFocusParams{Window: 5, Elevated: true}), `{"window":5,"elevated":true}`},
		"keyboard true": {marshalString(t, KeyboardSendParams{Window: 5, Steps: []KeyboardStep{{Key: &key}}, Elevated: true}), `{"window":5,"steps":[{"key":"Escape"}],"elevated":true}`},
		"mouse true":    {marshalString(t, MouseClickParams{Window: 5, X: 1, Y: 2, Elevated: true}), `{"window":5,"x":1,"y":2,"elevated":true}`},
		"mouse false":   {marshalString(t, MouseClickParams{Window: 5, X: 1, Y: 2}), `{"window":5,"x":1,"y":2}`},
	}
	for name, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: json = %s, want %s", name, c.got, c.want)
		}
	}
}
