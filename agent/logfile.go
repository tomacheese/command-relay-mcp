package agent

import (
	"io"
	"log"
	"os"
)

const maxLogFileBytes = 10 << 20

// OpenLogFile redirects the standard logger to path in append mode. An
// existing file larger than maxLogFileBytes is first moved to path+".1",
// replacing any previous generation. An empty path keeps the current
// output and returns a no-op closer.
func OpenLogFile(path string) (io.Closer, error) {
	if path == "" {
		return io.NopCloser(nil), nil
	}
	if info, err := os.Stat(path); err == nil && info.Size() > maxLogFileBytes {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	log.SetOutput(f)
	return f, nil
}
