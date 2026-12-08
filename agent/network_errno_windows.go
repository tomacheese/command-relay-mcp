package agent

import (
	"errors"

	"golang.org/x/sys/windows"
)

// Go's syscall.ECONNREFUSED on Windows is a placeholder that never matches
// what the socket layer returns, so the WSA codes are compared instead.
func isConnRefused(err error) bool { return errors.Is(err, windows.WSAECONNREFUSED) }

func isUnreachable(err error) bool {
	return errors.Is(err, windows.WSAENETUNREACH) || errors.Is(err, windows.WSAEHOSTUNREACH)
}
