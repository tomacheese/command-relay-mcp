//go:build !windows

package agent

import (
	"os"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestSnapshot_RejectsFilesWhoseSizeDoesNotMatchTheirContent(t *testing.T) {
	for _, path := range []string{"/proc/self/status", "/sys/class/net/lo/mtu"} {
		if _, err := os.Stat(path); err != nil {
			t.Logf("skipping %s: %v", path, err)
			continue
		}
		h := &FileHandlers{}
		_, rpcErr := readFileRPC(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(1 << 20)})
		if rpcErr == nil || rpcErr.Code != proto.ErrInvalidRequest {
			t.Fatalf("%s: error = %+v, want invalid_request", path, rpcErr)
		}
		if len(h.snapshots) != 0 {
			t.Fatalf("%s: %d snapshots left open", path, len(h.snapshots))
		}
	}
}

func TestSnapshot_AtomicReplacementDoesNotDisturbTransfer(t *testing.T) {
	h := &FileHandlers{}
	path := writeTemp(t, t.TempDir(), "f.bin", "0123456789")
	first := mustRead(t, h, FileReadParams{Path: path, Snapshot: true, MaxBytes: ptr(4)})

	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("REPLACED!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}

	rest := mustRead(t, h, FileReadParams{Path: path, SnapshotID: first.SnapshotID, Offset: ptr(4)})
	if decoded(t, rest) != "456789" || rest.SHA256 != sumHex("0123456789") {
		t.Fatalf("rest = %q sha %s, want the original bytes and digest", decoded(t, rest), rest.SHA256)
	}
}
