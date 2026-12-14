package agent

import (
	"os"
	"time"
)

const (
	renameMaxAttempts = 10
	renameRetryStep   = 10 * time.Millisecond
)

// renameFile is a test seam for injecting a rename failure.
var renameFile = renameReplacing

// renameReplacing renames like os.Rename, but retries the errors Windows
// reports while a concurrent rename or reader still holds the destination.
func renameReplacing(from, to string) error {
	return retryRename(os.Rename, isTransientRenameError, time.Sleep, from, to)
}

func retryRename(rename func(string, string) error, transient func(error) bool, sleep func(time.Duration), from, to string) error {
	err := rename(from, to)
	for attempt := 1; err != nil && transient(err) && attempt < renameMaxAttempts; attempt++ {
		sleep(time.Duration(attempt) * renameRetryStep)
		err = rename(from, to)
	}
	return err
}
