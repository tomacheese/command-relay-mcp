package backend

// NewDefaultBackend returns the platform's ProcessBackend for the given
// shell invocation.
func NewDefaultBackend(shell []string) ProcessBackend { return NewWindowsBackend(shell) }
