//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	"command-relay-mcp/internal/proto"
)

func TestFileRead_RejectsNonRegularFiles(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{fifo, "/dev/zero"} {
		t.Run(path, func(t *testing.T) {
			params, _ := json.Marshal(FileReadParams{Path: path})
			_, rpcErr := (&FileHandlers{}).Read(context.Background(), params)
			if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
				t.Fatalf("Read error = %+v, want invalid_request", rpcErr)
			}
		})
	}
}
