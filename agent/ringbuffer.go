package agent

import (
	"sync"
	"unicode/utf8"
)

// RingBuffer is a bounded, append-only byte stream with a monotonically
// increasing logical offset. Once capacity is exceeded, the oldest
// bytes are dropped; ReadFrom reports how many bytes between the caller's
// requested offset and the oldest retained byte were already dropped.
type RingBuffer struct {
	mu    sync.Mutex
	buf   []byte // logical bytes currently retained, oldest first
	cap   int
	start int64 // logical offset of buf[0]
}

func NewRingBuffer(capBytes int) *RingBuffer {
	// A negative cap would make Write slice past the end of buf and panic.
	if capBytes < 0 {
		capBytes = 0
	}
	return &RingBuffer{cap: capBytes}
}

func (r *RingBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	if over := len(r.buf) - r.cap; over > 0 {
		r.buf = r.buf[over:]
		r.start += int64(over)
	}
	return len(p), nil
}

// Len returns the total number of bytes ever written (the end offset).
func (r *RingBuffer) Len() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.start + int64(len(r.buf))
}

// Dropped returns how many bytes have ever been evicted from the head of
// the stream, regardless of any reader's offset.
func (r *RingBuffer) Dropped() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.start
}

func (r *RingBuffer) ReadFrom(offset int64, maxBytes int) (data []byte, nextOffset int64, droppedBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.readLocked(offset, maxBytes)
}

// ReadFromRunes is ReadFrom that holds back an incomplete trailing UTF-8
// sequence: it is left for the next read and nextOffset points at its first
// byte. final reports that the writer is done, so an incomplete tail at the
// end of the stream is delivered as is. Exception: when maxBytes alone leaves
// only a partial character, it is returned so the read still advances.
func (r *RingBuffer) ReadFromRunes(offset int64, maxBytes int, final bool) (data []byte, nextOffset int64, droppedBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, nextOffset, droppedBytes = r.readLocked(offset, maxBytes)
	if final && nextOffset >= r.start+int64(len(r.buf)) {
		return data, nextOffset, droppedBytes
	}
	// A chunk that is only an incomplete tail is held back too, unless maxBytes
	// cut the read short; then it is returned so a small maxBytes still advances.
	cutByMax := nextOffset < r.start+int64(len(r.buf))
	if n := incompleteRuneTail(data); n > 0 && (n < len(data) || !cutByMax) {
		data = data[:len(data)-n]
		nextOffset -= int64(n)
	}
	return data, nextOffset, droppedBytes
}

// incompleteRuneTail returns the length of a trailing, valid-so-far UTF-8
// prefix that lacks its remaining bytes, or 0 if the data does not end that way.
func incompleteRuneTail(data []byte) int {
	for n := 1; n < utf8.UTFMax && n <= len(data); n++ {
		b := data[len(data)-n]
		if !utf8.RuneStart(b) {
			continue
		}
		if !utf8.FullRune(data[len(data)-n:]) {
			return n
		}
		return 0
	}
	return 0
}

func (r *RingBuffer) readLocked(offset int64, maxBytes int) (data []byte, nextOffset int64, droppedBytes int64) {
	if offset < r.start {
		droppedBytes = r.start - offset
		offset = r.start
	}
	relStart := offset - r.start
	if relStart >= int64(len(r.buf)) {
		return nil, offset, droppedBytes
	}
	end := int64(len(r.buf))
	if maxBytes > 0 && relStart+int64(maxBytes) < end {
		end = relStart + int64(maxBytes)
	}
	out := make([]byte, end-relStart)
	copy(out, r.buf[relStart:end])
	return out, r.start + end, droppedBytes
}
