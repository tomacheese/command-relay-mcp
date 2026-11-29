package backend

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
)

func TestParseReadRoots(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	file := filepath.Join(dirA, "f.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ParseReadRoots(" " + dirA + " ;;" + dirB + ";")
	if err != nil {
		t.Fatalf("ParseReadRoots: %v", err)
	}
	if want := []string{dirA, dirB}; !reflect.DeepEqual(got, want) {
		t.Fatalf("roots = %v, want %v", got, want)
	}

	if got, err := ParseReadRoots(""); err != nil || got != nil {
		t.Fatalf("empty value = %v, %v; want nil, nil", got, err)
	}

	for raw, want := range map[string]string{
		"relative/dir":           `COMMAND_READ_ROOTS entry "relative/dir" is not an absolute path`,
		file:                     "COMMAND_READ_ROOTS entry " + strconv.Quote(file) + " is not a directory",
		filepath.Join(dirA, "x"): "",
	} {
		_, err := ParseReadRoots(raw)
		if err == nil {
			t.Fatalf("ParseReadRoots(%q) succeeded, want an error", raw)
		}
		if want != "" && err.Error() != want {
			t.Fatalf("ParseReadRoots(%q) error = %q, want %q", raw, err.Error(), want)
		}
	}
}

func TestGrantStateRoundTripAndCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sandbox-grants.json")

	if roots, err := LoadGrantState(path); roots != nil || err != nil {
		t.Fatalf("missing file = %v, %v; want nil, nil", roots, err)
	}
	if err := SaveGrantState(path, []string{`C:\`, `D:\`}); err != nil {
		t.Fatalf("SaveGrantState: %v", err)
	}
	roots, err := LoadGrantState(path)
	if err != nil || !reflect.DeepEqual(roots, []string{`C:\`, `D:\`}) {
		t.Fatalf("roots = %v, err = %v", roots, err)
	}

	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if roots, err := LoadGrantState(path); roots != nil || err == nil {
		t.Fatalf("corrupt file = %v, %v; want nil roots and an error", roots, err)
	}
}

func TestStaleGrants(t *testing.T) {
	got := StaleGrants([]string{`C:\`, `d:\Data`, `E:\`}, []string{`c:\`, `D:\DATA`})
	if want := []string{`E:\`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stale = %v, want %v", got, want)
	}
	if got := StaleGrants(nil, []string{`C:\`}); got != nil {
		t.Fatalf("stale with no previous grants = %v, want nil", got)
	}
}
