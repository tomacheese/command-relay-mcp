package agent

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestIsTransientRenameError(t *testing.T) {
	cases := []struct {
		name  string
		errno windows.Errno
		want  bool
	}{
		{"access denied", windows.ERROR_ACCESS_DENIED, true},
		{"sharing violation", windows.ERROR_SHARING_VIOLATION, true},
		{"file not found", windows.ERROR_FILE_NOT_FOUND, false},
	}
	for _, tc := range cases {
		err := &os.LinkError{Op: "rename", Old: "a", New: "b", Err: tc.errno}
		if got := isTransientRenameError(err); got != tc.want {
			t.Errorf("%s: isTransientRenameError() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
