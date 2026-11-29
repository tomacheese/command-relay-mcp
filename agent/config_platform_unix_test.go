//go:build !windows

package agent

import (
	"reflect"
	"testing"
)

func assertPlatformDefaultShell(t *testing.T, got []string) {
	t.Helper()
	if want := []string{"/bin/bash", "-lc"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("DefaultShell = %v, want %v", got, want)
	}
}
