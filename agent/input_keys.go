package agent

import (
	"fmt"
	"strings"
)

type modifier int

const (
	modCtrl modifier = iota + 1
	modAlt
	modShift
	modWin
)

// keyInfo is a virtual-key code. Extended keys need KEYEVENTF_EXTENDEDKEY,
// otherwise Windows reads them as the numpad keys.
type keyInfo struct {
	VK       uint16
	Extended bool
}

var modifierNames = map[string]modifier{"CTRL": modCtrl, "ALT": modAlt, "SHIFT": modShift, "WIN": modWin}

var modifierKeys = map[modifier]keyInfo{
	modCtrl:  {VK: 0xA2},
	modAlt:   {VK: 0xA4},
	modShift: {VK: 0xA0},
	modWin:   {VK: 0x5B, Extended: true},
}

// keyTable is the allowlist of non-modifier key names, upper-cased.
var keyTable = buildKeyTable()

func buildKeyTable() map[string]keyInfo {
	t := map[string]keyInfo{
		"UP": {0x26, true}, "DOWN": {0x28, true}, "LEFT": {0x25, true}, "RIGHT": {0x27, true},
		"HOME": {0x24, true}, "END": {0x23, true}, "PAGEUP": {0x21, true}, "PAGEDOWN": {0x22, true},
		"INSERT": {0x2D, true}, "DELETE": {0x2E, true},
		"BACKSPACE": {VK: 0x08}, "ENTER": {VK: 0x0D}, "TAB": {VK: 0x09}, "ESCAPE": {VK: 0x1B}, "SPACE": {VK: 0x20},
	}
	for c := 'A'; c <= 'Z'; c++ {
		t[string(c)] = keyInfo{VK: uint16(c)}
	}
	for c := '0'; c <= '9'; c++ {
		t[string(c)] = keyInfo{VK: uint16(c)}
	}
	for i := 1; i <= 12; i++ {
		t[fmt.Sprintf("F%d", i)] = keyInfo{VK: uint16(0x6F + i)}
	}
	return t
}

// parseChord reads modifiers joined by "+" followed by exactly one key from
// keyTable, for example "Ctrl+Shift+Tab". Unknown names fail; they are never
// typed as text.
func parseChord(s string) ([]modifier, keyInfo, error) {
	if s == "" {
		return nil, keyInfo{}, fmt.Errorf("key chord is empty")
	}
	var mods []modifier
	var key keyInfo
	haveKey := false
	for _, part := range strings.Split(s, "+") {
		if part == "" {
			return nil, keyInfo{}, fmt.Errorf("empty element in key chord %q", s)
		}
		name := strings.ToUpper(part)
		if m, ok := modifierNames[name]; ok {
			for _, have := range mods {
				if have == m {
					return nil, keyInfo{}, fmt.Errorf("modifier %q repeated in key chord %q", part, s)
				}
			}
			mods = append(mods, m)
			continue
		}
		k, ok := keyTable[name]
		if !ok {
			return nil, keyInfo{}, fmt.Errorf("unknown key %q in key chord %q", part, s)
		}
		if haveKey {
			return nil, keyInfo{}, fmt.Errorf("key chord %q has more than one non-modifier key", s)
		}
		key, haveKey = k, true
	}
	if !haveKey {
		return nil, keyInfo{}, fmt.Errorf("key chord %q has no key besides modifiers", s)
	}
	return mods, key, nil
}
