//go:build windows

package agent

import (
	"io/fs"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestOSErrorToRPCErrorWindowsErrnos(t *testing.T) {
	cases := []struct {
		name  string
		errno syscall.Errno
		code  string
	}{
		{"ERROR_BAD_NET_NAME", 67, proto.ErrInvalidRequest},
		{"ERROR_INVALID_NAME", 123, proto.ErrInvalidRequest},
		{"ERROR_BAD_PATHNAME", 161, proto.ErrInvalidRequest},
		{"ERROR_FILENAME_EXCED_RANGE", 206, proto.ErrInvalidRequest},
		{"ERROR_ACCESS_DENIED", 5, proto.ErrPermissionDenied},
		{"ERROR_NOT_READY", 21, proto.ErrInternal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := osErrorToRPCError(&fs.PathError{Op: "CreateFile", Path: "x", Err: c.errno})
			if got.Code != c.code {
				t.Fatalf("code = %q, want %q", got.Code, c.code)
			}
		})
	}
}

func TestResolveSearchRootMissingLongPathWindows(t *testing.T) {
	nested := t.TempDir()
	for range 40 {
		nested = filepath.Join(nested, "abcdef")
	}
	cases := map[string]string{
		"nested components": nested,
		"single component":  filepath.Join(t.TempDir(), strings.Repeat("a", 300)),
	}
	for name, root := range cases {
		t.Run(name, func(t *testing.T) {
			_, rpcErr := resolveSearchRoot(root)
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
				t.Fatalf("resolveSearchRoot error = %+v, want code %q", rpcErr, proto.ErrInvalidRequest)
			}
		})
	}
}
