//go:build windows

package agent

import "testing"

// filepath.IsLocal only knows Windows reserved device names on Windows.
func TestValidateArchiveName_ReservedDeviceName(t *testing.T) {
	_, err := validateArchiveName("a/NUL", false, true)
	if err == nil || err.Error() != `entry name "a/NUL" is not a local path` {
		t.Fatalf("error = %v, want entry name \"a/NUL\" is not a local path", err)
	}
}
