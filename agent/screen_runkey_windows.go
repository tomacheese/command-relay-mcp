//go:build windows

package agent

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/registry"
)

// Variables only so tests can use a throwaway subkey and value name instead of
// the real Run key.
var (
	screenRunKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	screenRunValue   = screenRunValueName
)

// RegisterScreenHelper makes Windows start the resident capture helper of exe
// at the next logon of the calling user.
func RegisterScreenHelper(exe string) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, screenRunKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open HKCU\\%s: %w", screenRunKeyPath, err)
	}
	defer key.Close()
	if err := key.SetStringValue(screenRunValue, screenRunCommand(exe)); err != nil {
		return fmt.Errorf("write the %s Run value: %w", screenRunValue, err)
	}
	return nil
}

// UnregisterScreenHelper removes the registration; a missing one is not an
// error.
func UnregisterScreenHelper() error {
	key, err := registry.OpenKey(registry.CURRENT_USER, screenRunKeyPath, registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open HKCU\\%s: %w", screenRunKeyPath, err)
	}
	defer key.Close()
	if err := key.DeleteValue(screenRunValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("delete the %s Run value: %w", screenRunValue, err)
	}
	return nil
}

func readScreenRunValue() (string, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, screenRunKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, _, err := key.GetStringValue(screenRunValue)
	return value, err
}
