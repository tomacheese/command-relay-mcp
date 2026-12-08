package agent

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"command-relay-mcp/internal/proto"
)

type testEntry struct {
	hdr  tar.Header
	body string
}

func dirEntry(name string) testEntry {
	return testEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}}
}

func fileEntry(name, body string, mode int64) testEntry {
	return testEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode}, body: body}
}

func buildTarGz(t *testing.T, entries ...testEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		hdr := e.hdr
		if hdr.Typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			t.Fatalf("WriteHeader(%q): %v", hdr.Name, err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatalf("Write(%q): %v", hdr.Name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func extractBytes(data []byte, staging string) (extractSummary, error) {
	return extractArchive(context.Background(), bytes.NewReader(data), staging)
}

// listTree returns every path below root, relative and slash-separated, with
// a trailing slash on directories.
func listTree(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	return paths
}

func equalStrings(a, b []string) bool {
	return strings.Join(a, "\x00") == strings.Join(b, "\x00")
}

func TestExtractArchive_ValidTree(t *testing.T) {
	staging := t.TempDir()
	data := buildTarGz(t,
		dirEntry("./"+"top/"),
		fileEntry("top/a.txt", "alpha", 0o644),
		fileEntry("omitted/parent/b.sh", "#!/bin/sh\n", 0o755),
		dirEntry("empty/"),
		fileEntry("zero.bin", "", 0o600),
	)
	summary, err := extractBytes(data, staging)
	if err != nil {
		t.Fatalf("extractArchive: %v", err)
	}
	if want := (extractSummary{Files: 3, Directories: 2, Bytes: 15}); summary != want {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}
	want := []string{"empty/", "omitted/", "omitted/parent/", "omitted/parent/b.sh", "top/", "top/a.txt", "zero.bin"}
	if got := listTree(t, staging); !equalStrings(got, want) {
		t.Fatalf("tree = %v, want %v", got, want)
	}
	if got, _ := os.ReadFile(filepath.Join(staging, "top", "a.txt")); string(got) != "alpha" {
		t.Fatalf("a.txt = %q", got)
	}
	if runtime.GOOS != "windows" {
		for name, wantExec := range map[string]bool{"top/a.txt": false, "omitted/parent/b.sh": true, "zero.bin": false} {
			info, err := os.Stat(filepath.Join(staging, filepath.FromSlash(name)))
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != map[bool]os.FileMode{false: 0o644, true: 0o755}[wantExec] {
				t.Errorf("%s mode = %o, want exec=%v", name, got, wantExec)
			}
		}
	}
}

func TestExtractArchive_EmptyArchiveIsValid(t *testing.T) {
	staging := t.TempDir()
	summary, err := extractBytes(buildTarGz(t), staging)
	if err != nil || summary != (extractSummary{}) {
		t.Fatalf("extractArchive = %+v, %v; want empty summary and no error", summary, err)
	}
	if got := listTree(t, staging); len(got) != 0 {
		t.Fatalf("tree = %v, want empty", got)
	}
}

func TestExtractArchive_RejectsBadNamesAndTypes(t *testing.T) {
	ok := fileEntry("ok.txt", "fine", 0o644)
	tests := []struct {
		name    string
		bad     testEntry
		wantErr string
	}{
		{"dot-dot", fileEntry("../evil", "x", 0o644), `invalid_request: entry name "../evil" contains a .. element`},
		{"nested dot-dot", fileEntry("a/../../evil", "x", 0o644), `invalid_request: entry name "a/../../evil" contains a .. element`},
		{"absolute", fileEntry("/abs/evil", "x", 0o644), `invalid_request: entry name "/abs/evil" is absolute`},
		{"empty element", fileEntry("a//b", "x", 0o644), `invalid_request: entry name "a//b" has an empty path element`},
		{"windows drive", fileEntry(`C:\evil`, "x", 0o644), `invalid_request: entry name "C:\\evil" contains a backslash`},
		{"windows traversal", fileEntry(`a\..\evil`, "x", 0o644), `invalid_request: entry name "a\\..\\evil" contains a backslash`},
		{"dir dot-dot", dirEntry("../evildir/"), `invalid_request: entry name "../evildir/" contains a .. element`},
		{"symlink", testEntry{hdr: tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "ok.txt"}}, `invalid_request: entry "link" has unsupported type "2"; only regular files and directories are extracted`},
		{"hard link", testEntry{hdr: tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "ok.txt"}}, `invalid_request: entry "hard" has unsupported type "1"; only regular files and directories are extracted`},
		{"device", testEntry{hdr: tar.Header{Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}}, `invalid_request: entry "dev" has unsupported type "3"; only regular files and directories are extracted`},
		{"fifo", testEntry{hdr: tar.Header{Name: "pipe", Typeflag: tar.TypeFifo}}, `invalid_request: entry "pipe" has unsupported type "6"; only regular files and directories are extracted`},
		{"pax global header", testEntry{hdr: tar.Header{Name: "pax", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "x"}}}, `invalid_request: entry "pax" has unsupported type "g"; only regular files and directories are extracted`},
	}
	for _, tt := range tests {
		for _, position := range []string{"first", "after valid entries"} {
			t.Run(tt.name+"/"+position, func(t *testing.T) {
				staging := t.TempDir()
				entries := []testEntry{tt.bad}
				if position != "first" {
					entries = []testEntry{dirEntry("d/"), ok, tt.bad}
				}
				_, err := extractBytes(buildTarGz(t, entries...), staging)
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %s", err, tt.wantErr)
				}
				if _, isArchive := err.(*archiveRPCError); !isArchive {
					t.Fatalf("error %T is not an archive error", err)
				}
				for _, p := range listTree(t, staging) {
					if p != "d/" && p != "ok.txt" {
						t.Errorf("staging contains %q created by a rejected archive", p)
					}
				}
				if _, statErr := os.Lstat(filepath.Join(filepath.Dir(staging), "evil")); statErr == nil {
					t.Fatal("a file was written outside the staging directory")
				}
			})
		}
	}
}

func TestExtractArchive_RejectsCollisions(t *testing.T) {
	tests := []struct {
		name    string
		entries []testEntry
		wantErr string
	}{
		{"duplicate file", []testEntry{fileEntry("a", "1", 0o644), fileEntry("a", "2", 0o644)}, `invalid_request: entry "a" collides with another entry:`},
		{"file over directory", []testEntry{dirEntry("a/"), fileEntry("a", "1", 0o644)}, `invalid_request: entry "a" collides with another entry:`},
		{"directory over file", []testEntry{fileEntry("a", "1", 0o644), dirEntry("a/")}, `invalid_request: entry "a/" collides with another entry:`},
		{"child of file", []testEntry{fileEntry("a", "1", 0o644), fileEntry("a/b", "2", 0o644)}, `invalid_request: entry "a/b" collides with another entry:`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := extractBytes(buildTarGz(t, tt.entries...), t.TempDir())
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want prefix %s", err, tt.wantErr)
			}
		})
	}
}

func TestExtractArchive_RejectsDamagedArchives(t *testing.T) {
	good := buildTarGz(t, fileEntry("a.txt", strings.Repeat("x", 4096), 0o644))

	t.Run("not gzip", func(t *testing.T) {
		_, err := extractBytes([]byte("plain text, not an archive"), t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive is not gzip-compressed: gzip: invalid header" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("corrupt gzip trailer", func(t *testing.T) {
		damaged := append([]byte(nil), good...)
		damaged[len(damaged)-6] ^= 0xff // CRC32 of the uncompressed data
		_, err := extractBytes(damaged, t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive is corrupt: gzip: invalid checksum" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("truncated archive", func(t *testing.T) {
		_, err := extractBytes(good[:len(good)/2], t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive is corrupt: unexpected EOF" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("entry shorter than its header", func(t *testing.T) {
		var raw bytes.Buffer
		tw := tar.NewWriter(&raw)
		tw.WriteHeader(&tar.Header{Name: "a.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: 10})
		tw.Write([]byte("short"))
		// Flush without Close so the padding and trailer blocks are missing.
		tw.Flush()
		var gz bytes.Buffer
		zw := gzip.NewWriter(&gz)
		zw.Write(raw.Bytes())
		zw.Close()
		_, err := extractBytes(gz.Bytes(), t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive is corrupt: unexpected EOF" {
			t.Fatalf("error = %v, want archive is corrupt: unexpected EOF", err)
		}
	})
}

func TestExtractArchive_LimitsAreEnforced(t *testing.T) {
	t.Run("entry count", func(t *testing.T) {
		defer func(old int) { maxExtractEntries = old }(maxExtractEntries)
		maxExtractEntries = 2
		_, err := extractBytes(buildTarGz(t, dirEntry("a/"), dirEntry("b/"), dirEntry("c/")), t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive has more than 2 entries" {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("file bytes", func(t *testing.T) {
		defer func(old int64) { maxExtractFileBytes = old }(maxExtractFileBytes)
		maxExtractFileBytes = 10
		_, err := extractBytes(buildTarGz(t, fileEntry("a", "123456", 0o644), fileEntry("b", "123456", 0o644)), t.TempDir())
		if err == nil || err.Error() != `invalid_request: entry "b" would exceed the 10 byte extraction limit` {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("decompressed stream", func(t *testing.T) {
		defer func(old int64) { maxExtractStreamBytes = old }(maxExtractStreamBytes)
		maxExtractStreamBytes = 4096
		_, err := extractBytes(buildTarGz(t, fileEntry("a", strings.Repeat("0", 8192), 0o644)), t.TempDir())
		if err == nil || err.Error() != "invalid_request: archive expands to more than 4096 bytes" {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestExtractArchive_RejectsPAXSparseEntries(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	if err := tw.WriteHeader(&tar.Header{Name: "small", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}); err != nil {
		t.Fatal(err)
	}
	tw.Write([]byte("x"))
	// A PAX 1.0 sparse entry: Size covers the 512-byte sparse map, and the
	// reader reports realsize as the entry size.
	paxRecord := func(k, v string) string {
		body := " " + k + "=" + v + "\n"
		n := len(body)
		for len(strconv.Itoa(n)+body) != n {
			n = len(strconv.Itoa(n) + body)
		}
		return strconv.Itoa(n) + body
	}
	pax := paxRecord("GNU.sparse.major", "1") + paxRecord("GNU.sparse.minor", "0") +
		paxRecord("GNU.sparse.name", "big") + paxRecord("GNU.sparse.realsize", "1048576")
	// tar.Writer cannot emit an arbitrary PAX header, so write the block by hand
	// after flushing the entry before it.
	if err := tw.Flush(); err != nil {
		t.Fatal(err)
	}
	block := make([]byte, 512)
	copy(block, "PaxHeader/big")
	copy(block[100:], "0000644\x00")
	copy(block[124:], fmt.Sprintf("%011o\x00", len(pax)))
	block[156] = tar.TypeXHeader
	copy(block[257:], "ustar\x0000")
	copy(block[148:156], "        ")
	sum := 0
	for _, c := range block {
		sum += int(c)
	}
	copy(block[148:], fmt.Sprintf("%06o\x00 ", sum))
	raw.Write(block)
	raw.Write(append([]byte(pax), make([]byte, 512-len(pax)%512)...))
	if err := tw.WriteHeader(&tar.Header{Name: "big", Typeflag: tar.TypeReg, Mode: 0o644, Size: 512}); err != nil {
		t.Fatal(err)
	}
	sparseMap := make([]byte, 512)
	copy(sparseMap, "0\n")
	tw.Write(sparseMap)
	tw.Close()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(raw.Bytes())
	zw.Close()

	staging := t.TempDir()
	_, err := extractBytes(gz.Bytes(), staging)
	if err == nil || err.Error() != `invalid_request: entry "big" is a sparse file; sparse entries are not extracted` {
		t.Fatalf("error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(staging, "big")); !os.IsNotExist(statErr) {
		t.Fatalf("sparse entry was created: %v", statErr)
	}
}

func TestExtractArchive_CanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := extractArchive(ctx, bytes.NewReader(buildTarGz(t, fileEntry("a", "1", 0o644))), t.TempDir())
	var archiveErr *archiveRPCError
	if err == nil || err.Error() != "timeout: archive extraction was canceled" || !asArchiveError(err, &archiveErr) || archiveErr.rpc.Code != proto.ErrTimeout {
		t.Fatalf("error = %v, want timeout: archive extraction was canceled", err)
	}
}

func asArchiveError(err error, target **archiveRPCError) bool {
	e, ok := err.(*archiveRPCError)
	if ok {
		*target = e
	}
	return ok
}

func TestExtractArchive_LegacyRegularTypeflag(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	if err := tw.WriteHeader(&tar.Header{Name: "legacy.txt", Typeflag: tar.TypeRegA, Mode: 0o644, Size: 2}); err != nil { //nolint:staticcheck // the legacy flag is the case under test
		t.Fatal(err)
	}
	tw.Write([]byte("hi"))
	tw.Close()
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(raw.Bytes())
	zw.Close()

	staging := t.TempDir()
	if _, err := extractBytes(gz.Bytes(), staging); err != nil {
		t.Fatalf("extractArchive: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(staging, "legacy.txt")); string(got) != "hi" {
		t.Fatalf("legacy.txt = %q", got)
	}
}
