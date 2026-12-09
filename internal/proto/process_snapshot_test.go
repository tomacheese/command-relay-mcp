package proto

import (
	"encoding/json"
	"testing"
)

func TestProcessSnapshotIsNotMutating(t *testing.T) {
	if IsMutatingMethod(MethodProcessSnapshot) {
		t.Fatal("process.snapshot must not be a mutating method")
	}
}

func TestProcessInfoOmitsMissingFields(t *testing.T) {
	data, err := json.Marshal(ProcessInfo{PID: 1, PPID: 0, Name: "init"})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if got, want := string(data), `{"pid":1,"ppid":0,"name":"init"}`; got != want {
		t.Fatalf("minimal process = %s, want %s", got, want)
	}
}

func TestProcessInfoKeepsZeroValues(t *testing.T) {
	zeroF, zeroU := 0.0, uint64(0)
	data, err := json.Marshal(ProcessInfo{PID: 2, PPID: 1, Name: "x", CPUSeconds: &zeroF, CPUPercent: &zeroF, RSSBytes: &zeroU, ElapsedSeconds: &zeroU})
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"pid":2,"ppid":1,"name":"x","cpu_seconds":0,"cpu_percent":0,"rss_bytes":0,"elapsed_seconds":0}`
	if got := string(data); got != want {
		t.Fatalf("process = %s, want %s", got, want)
	}
}
