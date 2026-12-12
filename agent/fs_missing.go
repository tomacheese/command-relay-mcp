package agent

import "os"

// isMissingPath reports whether err means the path does not exist or cannot
// name an existing object. Only osErrorToRPCError uses it to answer
// invalid_request; call sites that read "missing" as "safe to create" keep
// os.IsNotExist, because the extra platform errors are not that.
func isMissingPath(err error) bool {
	return os.IsNotExist(err) || isMissingPathPlatform(err)
}
