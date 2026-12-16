package agent

import (
	"errors"
	"testing"
)

func TestRequireDefaultDesktop(t *testing.T) {
	for name, want := range map[string]error{
		"Default": nil, "default": nil,
		"Winlogon": errSecureDesktopActive, "Screen-saver": errSecureDesktopActive, "": errSecureDesktopActive,
	} {
		if got := requireDefaultDesktop(name); !errors.Is(got, want) && got != want {
			t.Errorf("requireDefaultDesktop(%q) = %v, want %v", name, got, want)
		}
	}
}
