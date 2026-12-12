package agent

import "testing"

func TestRingBuffer_ReadFromOffset(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("hello "))
	rb.Write([]byte("world"))

	data, next, dropped := rb.ReadFrom(0, 64)
	if string(data) != "hello world" || dropped != 0 {
		t.Fatalf("data=%q next=%d dropped=%d", data, next, dropped)
	}
	if next != 11 {
		t.Fatalf("next = %d, want 11", next)
	}

	data2, next2, _ := rb.ReadFrom(next, 64)
	if len(data2) != 0 || next2 != next {
		t.Fatalf("expected no new data, got %q next=%d", data2, next2)
	}
}

func TestRingBuffer_DropsOldDataAndReportsTruncation(t *testing.T) {
	rb := NewRingBuffer(4) // tiny capacity to force wraparound
	rb.Write([]byte("ab"))
	rb.Write([]byte("cd"))
	rb.Write([]byte("ef")) // "ab" is now dropped; buffer holds "cdef"

	data, next, dropped := rb.ReadFrom(0, 64)
	if dropped != 2 {
		t.Fatalf("dropped = %d, want 2", dropped)
	}
	if string(data) != "cdef" {
		t.Fatalf("data = %q", data)
	}
	if next != 6 {
		t.Fatalf("next = %d, want 6", next)
	}
}

func TestRingBuffer_MaxBytesLimitsRead(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("0123456789"))
	data, next, _ := rb.ReadFrom(0, 4)
	if string(data) != "0123" || next != 4 {
		t.Fatalf("data=%q next=%d", data, next)
	}
}

func TestRingBuffer_DroppedBytesIsGapBetweenOffsetAndOldestRetained(t *testing.T) {
	rb := NewRingBuffer(4)
	rb.Write([]byte("abcdefgh"))

	data, next, dropped := rb.ReadFrom(0, 0)
	if string(data) != "efgh" || next != 8 || dropped != 4 {
		t.Fatalf("data=%q next=%d dropped=%d, want efgh/8/4", data, next, dropped)
	}

	data, next, dropped = rb.ReadFrom(6, 0)
	if string(data) != "gh" || next != 8 || dropped != 0 {
		t.Fatalf("data=%q next=%d dropped=%d, want gh/8/0", data, next, dropped)
	}
}

func TestRingBuffer_Dropped(t *testing.T) {
	rb := NewRingBuffer(4)
	rb.Write([]byte("abcd"))
	if got := rb.Dropped(); got != 0 {
		t.Fatalf("Dropped before eviction = %d, want 0", got)
	}
	rb.Write([]byte("ef"))
	if got := rb.Dropped(); got != 2 {
		t.Fatalf("Dropped after eviction = %d, want 2", got)
	}
}

func TestRingBuffer_ReadFromRunes_HoldsBackSplitRune(t *testing.T) {
	const a = "あ" // E3 81 82
	rb := NewRingBuffer(1024)
	rb.Write([]byte("x" + a[:2]))

	data, next, _ := rb.ReadFromRunes(0, 64, false)
	if string(data) != "x" || next != 1 {
		t.Fatalf("first read data=%q next=%d, want \"x\" next=1", data, next)
	}

	rb.Write([]byte(a[2:]))
	data, next, _ = rb.ReadFromRunes(next, 64, false)
	if string(data) != a || next != 4 {
		t.Fatalf("second read data=%q next=%d, want %q next=4", data, next, a)
	}
}

func TestRingBuffer_ReadFromRunes_MaxBytesCutsInsideRune(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("xあ"))

	data, next, _ := rb.ReadFromRunes(0, 3, true)
	if string(data) != "x" || next != 1 {
		t.Fatalf("data=%q next=%d, want \"x\" next=1", data, next)
	}
	data, next, _ = rb.ReadFromRunes(next, 3, true)
	if string(data) != "あ" || next != 4 {
		t.Fatalf("data=%q next=%d, want あ next=4", data, next)
	}
}

func TestRingBuffer_ReadFromRunes_AlwaysAdvances(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("あ"))

	data, next, _ := rb.ReadFromRunes(0, 1, false)
	if len(data) != 1 || next != 1 {
		t.Fatalf("maxBytes=1 must still advance: data=%x next=%d", data, next)
	}
}

func TestRingBuffer_ReadFromRunes_HoldsBackLoneIncompleteTail(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("x\xe3\x81"))

	data, next, _ := rb.ReadFromRunes(0, 64, false)
	if string(data) != "x" || next != 1 {
		t.Fatalf("first read: data=%q next=%d", data, next)
	}
	data, next, _ = rb.ReadFromRunes(1, 64, false)
	if len(data) != 0 || next != 1 {
		t.Fatalf("lone incomplete tail must be held back: data=%x next=%d", data, next)
	}
	rb.Write([]byte("\x82"))
	data, next, _ = rb.ReadFromRunes(1, 64, false)
	if string(data) != "あ" || next != 4 {
		t.Fatalf("completed rune: data=%q next=%d", data, next)
	}
}

func TestRingBuffer_ReadFromRunes_FinalDeliversPartialRune(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("a\xe3\x81"))

	data, next, _ := rb.ReadFromRunes(0, 64, true)
	if string(data) != "a\xe3\x81" || next != 3 {
		t.Fatalf("final read data=%x next=%d, want all 3 bytes", data, next)
	}
}

func TestRingBuffer_ReadFromRunes_InvalidBytesAreNotHeldBack(t *testing.T) {
	rb := NewRingBuffer(1024)
	rb.Write([]byte("a\xff"))

	data, next, _ := rb.ReadFromRunes(0, 64, false)
	if string(data) != "a\xff" || next != 2 {
		t.Fatalf("data=%x next=%d, want both bytes", data, next)
	}
}

// A negative capacity must not make Write slice out of range.
func TestRingBuffer_NegativeCapacityDoesNotPanic(t *testing.T) {
	r := NewRingBuffer(-1)
	if _, err := r.Write([]byte("hi")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if r.Dropped() != 2 || r.Len() != 2 {
		t.Fatalf("Dropped/Len = %d/%d, want 2/2", r.Dropped(), r.Len())
	}
	if data, _, _ := r.ReadFrom(0, 0); len(data) != 0 {
		t.Fatalf("ReadFrom data = %q, want empty", data)
	}
}
