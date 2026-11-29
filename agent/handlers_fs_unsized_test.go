package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

func TestReadUnsized_ReadsContentDespiteZeroStatSize(t *testing.T) {
	data, size, rpcErr := readUnsized(strings.NewReader("hello world"), 0, nil)
	if rpcErr != nil {
		t.Fatalf("readUnsized: %+v", rpcErr)
	}
	if string(data) != "hello world" || size != 11 {
		t.Fatalf("got %q size %d, want %q size 11", data, size, "hello world")
	}
}

func TestReadUnsized_MaxBytesLeavesHasMore(t *testing.T) {
	max := int64(5)
	data, size, rpcErr := readUnsized(strings.NewReader("hello world"), 0, &max)
	if rpcErr != nil {
		t.Fatalf("readUnsized: %+v", rpcErr)
	}
	if string(data) != "hello" || size != 6 {
		t.Fatalf("got %q size %d, want %q size 6 (more remaining)", data, size, "hello")
	}
}

func TestReadUnsized_RejectsOversizedWithoutMaxBytes(t *testing.T) {
	_, _, rpcErr := readUnsized(strings.NewReader(strings.Repeat("a", int(proto.MaxFileReadBytes)+1)), 0, nil)
	if rpcErr == nil || rpcErr.Code != proto.ErrFileTooLarge {
		t.Fatalf("got %+v, want ErrFileTooLarge", rpcErr)
	}
}

func TestReadOpenedFile_EmptyFileReturnsEmpty(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "empty"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, size, rpcErr := readOpenedFile(f, 0, nil)
	if rpcErr != nil || len(data) != 0 || size != 0 {
		t.Fatalf("got %q size %d err %+v, want empty", data, size, rpcErr)
	}
}

func TestReadOpenedFile_StatSizeLargerThanContentEndsAtEOF(t *testing.T) {
	f, err := os.Open("/sys/class/net/lo/mtu")
	if err != nil {
		t.Skipf("sysfs attribute unavailable: %v", err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() == 0 {
		t.Skip("sysfs attribute does not report a stat size")
	}
	data, size, rpcErr := readOpenedFile(f, 0, nil)
	if rpcErr != nil || size != int64(len(data)) {
		t.Fatalf("got %d bytes size %d err %+v, want size equal to content length", len(data), size, rpcErr)
	}
}
