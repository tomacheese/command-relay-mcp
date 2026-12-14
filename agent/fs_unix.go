//go:build !windows

package agent

import (
	"os"

	"golang.org/x/sys/unix"
)

// openForRead opens path without blocking so a FIFO or similar special file
// cannot hang the handler before readOpenedFile rejects it.
func openForRead(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		// A bare errno names no file; os.Open's *PathError does, so match it.
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
