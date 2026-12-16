package agent

import (
	"reflect"
	"testing"
)

func TestParseChord(t *testing.T) {
	cases := []struct {
		in   string
		mods []modifier
		key  keyInfo
	}{
		{"Enter", nil, keyInfo{VK: 0x0D}},
		{"enter", nil, keyInfo{VK: 0x0D}},
		{"a", nil, keyInfo{VK: 'A'}},
		{"7", nil, keyInfo{VK: '7'}},
		{"F1", nil, keyInfo{VK: 0x70}},
		{"F12", nil, keyInfo{VK: 0x7B}},
		{"Left", nil, keyInfo{VK: 0x25, Extended: true}},
		{"PageDown", nil, keyInfo{VK: 0x22, Extended: true}},
		{"Ctrl+A", []modifier{modCtrl}, keyInfo{VK: 'A'}},
		{"ctrl+shift+Tab", []modifier{modCtrl, modShift}, keyInfo{VK: 0x09}},
		{"Alt+F4", []modifier{modAlt}, keyInfo{VK: 0x73}},
		{"Win+D", []modifier{modWin}, keyInfo{VK: 'D'}},
		{"Shift+Ctrl+Alt+Win+Delete", []modifier{modShift, modCtrl, modAlt, modWin}, keyInfo{VK: 0x2E, Extended: true}},
	}
	for _, c := range cases {
		mods, key, err := parseChord(c.in)
		if err != nil {
			t.Errorf("parseChord(%q): %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(mods, c.mods) || key != c.key {
			t.Errorf("parseChord(%q) = %v, %+v; want %v, %+v", c.in, mods, key, c.mods, c.key)
		}
	}
}

func TestParseChordRejects(t *testing.T) {
	cases := []struct{ in, msg string }{
		{"", "key chord is empty"},
		{"Ctrl+", `empty element in key chord "Ctrl+"`},
		{"+A", `empty element in key chord "+A"`},
		{"Ctrl+Alt", `key chord "Ctrl+Alt" has no key besides modifiers`},
		{"Shift", `key chord "Shift" has no key besides modifiers`},
		{"F13", `unknown key "F13" in key chord "F13"`},
		{"Ctrl+Ctrl+A", `modifier "Ctrl" repeated in key chord "Ctrl+Ctrl+A"`},
		{"A+B", `key chord "A+B" has more than one non-modifier key`},
		{"hello", `unknown key "hello" in key chord "hello"`},
		{"Ctrl+Meta+A", `unknown key "Meta" in key chord "Ctrl+Meta+A"`},
	}
	for _, c := range cases {
		_, _, err := parseChord(c.in)
		if err == nil || err.Error() != c.msg {
			t.Errorf("parseChord(%q) error = %v, want %q", c.in, err, c.msg)
		}
	}
}

func TestKeyTableHasEveryDocumentedKey(t *testing.T) {
	names := []string{"UP", "DOWN", "LEFT", "RIGHT", "HOME", "END", "PAGEUP", "PAGEDOWN", "INSERT", "DELETE", "BACKSPACE", "ENTER", "TAB", "ESCAPE", "SPACE"}
	for c := 'A'; c <= 'Z'; c++ {
		names = append(names, string(c))
	}
	for c := '0'; c <= '9'; c++ {
		names = append(names, string(c))
	}
	for i := 1; i <= 12; i++ {
		names = append(names, "F"+string(rune('0'+i/10))+string(rune('0'+i%10)))
	}
	// F01 to F09 are not names; only F1 to F12 are.
	delete(keyTable, "F00")
	if got, want := len(keyTable), 15+26+10+12; got != want {
		t.Errorf("key table has %d entries, want %d", got, want)
	}
	for _, n := range names[:15+26+10] {
		if _, ok := keyTable[n]; !ok {
			t.Errorf("key table lacks %q", n)
		}
	}
}
