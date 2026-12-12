package agent

import (
	"errors"

	"golang.org/x/sys/windows"
)

// Go's os.IsNotExist on Windows covers only ERROR_FILE_NOT_FOUND,
// ERROR_PATH_NOT_FOUND and ERROR_BAD_NETPATH. These are the other errors
// Windows returns for a share or path that does not exist or cannot exist
// (missing UNC share, over-long or malformed name).
func isMissingPathPlatform(err error) bool {
	return errors.Is(err, windows.ERROR_BAD_NET_NAME) ||
		errors.Is(err, windows.ERROR_FILENAME_EXCED_RANGE) ||
		errors.Is(err, windows.ERROR_INVALID_NAME) ||
		errors.Is(err, windows.ERROR_BAD_PATHNAME)
}
