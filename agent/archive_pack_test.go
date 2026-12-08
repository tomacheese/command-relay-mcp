package agent

import (
	"bytes"
	"context"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func pack(t *testing.T, root string, opts packOptions) ([]byte, packResult, error) {
	t.Helper()
	if opts.MaxArchiveBytes == 0 {
		opts.MaxArchiveBytes = 1 << 30
	}
	var buf bytes.Buffer
	res, err := packDirectory(context.Background(), root, opts, &buf)
	return buf.Bytes(), res, err
}

func mustPackAndExtract(t *testing.T, root string, opts packOptions) (string, packResult) {
	t.Helper()
	data, res, err := pack(t, root, opts)
	if err != nil {
		t.Fatalf("packDirectory: %v", err)
	}
	staging := t.TempDir()
	if _, err := extractBytes(data, staging); err != nil {
		t.Fatalf("extractArchive: %v", err)
	}
	return staging, res
}

func TestPackDirectory_RoundTripsThroughExtract(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"a.txt":         "alpha",
		"sub/b.txt":     "bravo",
		"sub/deep/c.sh": "#!/bin/sh\n",
		"zero.bin":      "",
	})
	if err := os.MkdirAll(filepath.Join(src, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(src, "sub", "deep", "c.sh"), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	got, res := mustPackAndExtract(t, src, packOptions{})
	want := []string{"a.txt", "empty/", "sub/", "sub/b.txt", "sub/deep/", "sub/deep/c.sh", "zero.bin"}
	if tree := listTree(t, got); !equalStrings(tree, want) {
		t.Fatalf("tree = %v, want %v", tree, want)
	}
	if res != (packResult{Entries: 7}) {
		t.Fatalf("result = %+v, want 7 entries and nothing skipped", res)
	}
	if body, _ := os.ReadFile(filepath.Join(got, "sub", "b.txt")); string(body) != "bravo" {
		t.Fatalf("sub/b.txt = %q", body)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(got, "sub", "deep", "c.sh"))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("c.sh mode = %v, %v; want 0755", info, err)
		}
	}
}

func TestPackDirectory_ExcludeGlobs(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"keep.txt":          "k",
		"drop.log":          "d",
		"sub/drop.log":      "d",
		"sub/keep.txt":      "k",
		"node_modules/x.js": "x",
		"a/node_modules/y":  "y",
		"a/b.txt":           "b",
	})
	got, res := mustPackAndExtract(t, src, packOptions{Exclude: []string{"*.log", "node_modules"}})
	want := []string{"a/", "a/b.txt", "keep.txt", "sub/", "sub/keep.txt"}
	if tree := listTree(t, got); !equalStrings(tree, want) {
		t.Fatalf("tree = %v, want %v", tree, want)
	}
	if res.Entries != 5 {
		t.Fatalf("entries = %d, want 5", res.Entries)
	}
}

func TestPackDirectory_ExcludeNeverDropsTheRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "node_modules")
	writeTree(t, root, map[string]string{"x.js": "x"})
	got, _ := mustPackAndExtract(t, root, packOptions{Exclude: []string{"node_modules"}})
	if tree := listTree(t, got); !equalStrings(tree, []string{"x.js"}) {
		t.Fatalf("tree = %v, want [x.js]", tree)
	}
}

func TestPackDirectory_SizeCap(t *testing.T) {
	src := t.TempDir()
	data := make([]byte, 256<<10)
	rand.New(rand.NewSource(109)).Read(data)
	writeTree(t, src, map[string]string{"random.bin": string(data)})

	full, _, err := pack(t, src, packOptions{})
	if err != nil {
		t.Fatal(err)
	}
	size := int64(len(full))

	for _, tt := range []struct {
		name string
		max  int64
	}{
		{"trips while writing content", 1024},
		{"trips on the final flush", size - 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := pack(t, src, packOptions{MaxArchiveBytes: tt.max})
			if !errors.Is(err, errArchiveTooLarge) {
				t.Fatalf("error = %v, want archive too large", err)
			}
		})
	}
	if _, _, err := pack(t, src, packOptions{MaxArchiveBytes: size}); err != nil {
		t.Fatalf("a cap equal to the archive size must succeed: %v", err)
	}
}

func TestPackDirectory_RejectsNamesExtractionWouldReject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a backslash is a path separator on Windows")
	}
	src := t.TempDir()
	writeTree(t, src, map[string]string{`a\b`: "x"})
	_, _, err := pack(t, src, packOptions{})
	want := `cannot archive ` + filepath.Join(src, `a\b`) + `: entry name "a\\b" contains a backslash`
	if !errors.Is(err, errUnarchivableName) || err.Error() != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestPackDirectory_DetectsAFileChangingWhilePacked(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(t *testing.T, path string)
	}{
		{"grows", func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString("more")
			f.Close()
		}},
		{"shrinks", func(t *testing.T, path string) {
			if err := os.Truncate(path, 1); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := t.TempDir()
			writeTree(t, src, map[string]string{"f.txt": "0123456789"})
			target := filepath.Join(src, "f.txt")
			packAfterHeader = func(path string) { tt.mutate(t, path) }
			defer func() { packAfterHeader = func(string) {} }()
			_, _, err := pack(t, src, packOptions{})
			if !errors.Is(err, errSourceChanged) || !strings.HasSuffix(err.Error(), target) {
				t.Fatalf("error = %v, want source changed for %s", err, target)
			}
		})
	}
}

func TestPackDirectory_CanceledContext(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]string{"f.txt": "x"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	_, err := packDirectory(ctx, src, packOptions{MaxArchiveBytes: 1 << 20}, &buf)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context canceled", err)
	}
}
