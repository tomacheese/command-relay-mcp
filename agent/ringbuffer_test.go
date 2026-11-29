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
