package agent

import (
	"errors"
	"io/fs"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestOSErrorToRPCErrorMissingPath(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"not exist", &fs.PathError{Op: "stat", Path: "x", Err: fs.ErrNotExist}, proto.ErrInvalidRequest},
		{"permission", &fs.PathError{Op: "open", Path: "x", Err: fs.ErrPermission}, proto.ErrPermissionDenied},
		{"unrelated", errors.New("boom"), proto.ErrInternal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := osErrorToRPCError(c.err)
			if got.Code != c.code {
				t.Fatalf("code = %q, want %q", got.Code, c.code)
			}
		})
	}
}
