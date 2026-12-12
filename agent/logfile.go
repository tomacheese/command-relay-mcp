package agent

import (
	"io"
	"log"
	"os"
	"sync"
	"time"
)

const maxLogFileBytes = 10 << 20

// logReopenCheckInterval bounds how often a write checks whether the log
// path still names the open file. Lines written between a rotation and the
// next check go to the old file.
const logReopenCheckInterval = time.Second

// rotatingFile is an append-only log file that follows its path: when the
// path is renamed away or deleted (external rotation), the next check reopens
// it, so the log does not stay on a rotated or unlinked inode.
type rotatingFile struct {
	mu        sync.Mutex
	path      string
	f         *os.File
	interval  time.Duration
	lastCheck time.Time
	closed    bool
}

func openRotatingFile(path string) (*rotatingFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &rotatingFile{path: path, f: f, interval: logReopenCheckInterval, lastCheck: time.Now()}, nil
}

// Write reopens the file first when the path no longer names the open one.
// A failed check or reopen never fails the write: the old descriptor keeps
// taking lines and the next interval retries.
func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, os.ErrClosed
	}
	if now := time.Now(); now.Sub(r.lastCheck) >= r.interval {
		r.lastCheck = now
		r.reopenIfMoved()
	}
	return r.f.Write(p)
}

func (r *rotatingFile) reopenIfMoved() {
	if cur, err := os.Stat(r.path); err == nil {
		if open, err := r.f.Stat(); err != nil || os.SameFile(cur, open) {
			return
		}
	} else if !os.IsNotExist(err) {
		return
	}
	nf, err := os.OpenFile(r.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	r.f.Close()
	r.f = nf
}

// Close is idempotent: the Agent's shutdown path can call it twice.
func (r *rotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	return r.f.Close()
}

// OpenLogFile redirects the standard logger to path in append mode. An
// existing file larger than maxLogFileBytes is first moved to path+".1",
// replacing any previous generation. While the Agent runs, the file is
// reopened when it is renamed or deleted from outside. An empty path keeps
// the current output and returns a no-op closer.
func OpenLogFile(path string) (io.Closer, error) {
	if path == "" {
		return io.NopCloser(nil), nil
	}
	if info, err := os.Stat(path); err == nil && info.Size() > maxLogFileBytes {
		if err := os.Rename(path, path+".1"); err != nil {
			return nil, err
		}
	}
	rf, err := openRotatingFile(path)
	if err != nil {
		return nil, err
	}
	log.SetOutput(rf)
	return rf, nil
}
