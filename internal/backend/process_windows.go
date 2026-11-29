package backend

import "errors"

type windowsBackend struct{ shell []string }

// NewWindowsBackend returns a ProcessBackend that wraps every command with
// the given shell invocation.
func NewWindowsBackend(shell []string) ProcessBackend { return &windowsBackend{shell: shell} }

func (w *windowsBackend) Start(opts StartOptions) (ProcessHandle, error) {
	return nil, errors.New("windows backend not implemented")
}
