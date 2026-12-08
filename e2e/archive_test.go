package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"command-relay-mcp/agent"
)

// downloadDirectory pulls a directory through directory_download in chunks of
// chunkBytes and returns the assembled archive.
func downloadDirectory(t *testing.T, h *harness, path, encoding string, chunkBytes int) ([]byte, agent.DirectoryDownloadResult) {
	t.Helper()
	var start agent.DirectoryDownloadResult
	h.callTool(t, "directory_download", map[string]any{"device_id": "e2e-device", "path": path, "max_archive_bytes": 64 << 20}, &start)
	if start.Chunk != nil || start.DownloadID == "" {
		t.Fatalf("start = %+v, want a download_id and no chunk", start)
	}
	var got []byte
	for {
		var out agent.DirectoryDownloadResult
		h.callTool(t, "directory_download", map[string]any{
			"device_id": "e2e-device", "path": path, "download_id": start.DownloadID,
			"offset": len(got), "max_bytes": chunkBytes, "encoding": encoding,
		}, &out)
		if out.Chunk == nil || out.Chunk.Offset != int64(len(got)) {
			t.Fatalf("chunk = %+v at offset %d", out.Chunk, len(got))
		}
		data := downloadChunkBytes(t, out.Chunk)
		if out.Chunk.ChunkSHA256 != sha256HexOf(data) {
			t.Fatalf("chunk_sha256 = %s at offset %d, want %s", out.Chunk.ChunkSHA256, len(got), sha256HexOf(data))
		}
		got = append(got, data...)
		if !out.Chunk.HasMore {
			break
		}
	}
	if int64(len(got)) != start.Size || sha256HexOf(got) != start.SHA256 {
		t.Fatalf("assembled %d bytes sha256 %s, start says %d bytes sha256 %s", len(got), sha256HexOf(got), start.Size, start.SHA256)
	}
	return got, start
}

// uploadArchive sends data with archive_upload in chunks of chunkBytes and
// commits on the last one.
func uploadArchive(t *testing.T, h *harness, destination, id string, data []byte, chunkBytes int) agent.ArchiveUploadResult {
	t.Helper()
	var res agent.ArchiveUploadResult
	for offset := 0; offset < len(data) || offset == 0; offset += chunkBytes {
		end := min(offset+chunkBytes, len(data))
		args := map[string]any{
			"device_id": "e2e-device", "destination": destination, "upload_id": id, "offset": offset,
			"content_base64": base64.StdEncoding.EncodeToString(data[offset:end]),
		}
		if end == len(data) {
			args["commit"] = true
			args["expected_sha256"] = sha256HexOf(data)
		}
		res = agent.ArchiveUploadResult{}
		h.callTool(t, "archive_upload", args, &res)
	}
	return res
}

// treeDigest maps each relative path below root to its file SHA-256, or to
// "dir" for a directory.
func treeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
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
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		tree[rel] = sha256HexOf(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestE2E_DirectoryRoundTrip(t *testing.T) {
	for _, encoding := range []string{"gzip", "identity"} {
		t.Run(encoding, func(t *testing.T) {
			h := newHarness(t)
			src := t.TempDir()
			big := make([]byte, 2<<20+12345)
			rand.New(rand.NewSource(109)).Read(big)
			files := map[string][]byte{
				"big.bin":          big,
				"bin/run.sh":       []byte("#!/bin/sh\necho hi\n"),
				"docs/readme.txt":  []byte(strings.Repeat("hello archive\n", 100)),
				"docs/nested/a.go": []byte("package a\n"),
				"zero.dat":         {},
			}
			for name, data := range files {
				path := filepath.Join(src, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Join(src, "empty"), 0o755); err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" {
				if err := os.Chmod(filepath.Join(src, "bin", "run.sh"), 0o750); err != nil {
					t.Fatal(err)
				}
			}

			archive, start := downloadDirectory(t, h, src, encoding, 1<<20)
			if start.Entries != 9 || start.SkippedSymlinks != 0 || start.SkippedOther != 0 {
				t.Fatalf("start = %+v, want 9 entries and nothing skipped", start)
			}

			dest := filepath.Join(t.TempDir(), "deployed")
			res := uploadArchive(t, h, dest, "round-trip", archive, 1<<20)
			if !res.Committed || res.Extracted == nil || res.Extracted.Files != 5 || res.Extracted.Directories != 4 {
				t.Fatalf("upload result = %+v extracted=%+v", res, res.Extracted)
			}
			want, got := treeDigest(t, src), treeDigest(t, dest)
			if len(got) != len(want) {
				t.Fatalf("destination has %d entries, want %d: %v", len(got), len(want), got)
			}
			for name, digest := range want {
				if got[name] != digest {
					t.Errorf("%s = %q, want %q", name, got[name], digest)
				}
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(filepath.Join(dest, "bin", "run.sh"))
				if err != nil || info.Mode().Perm() != 0o755 {
					t.Fatalf("run.sh mode = %v, %v; want 0755", info, err)
				}
			}
			if entries, _ := os.ReadDir(filepath.Dir(dest)); len(entries) != 1 {
				t.Fatalf("destination parent has %d entries, want only the destination", len(entries))
			}
		})
	}
}

func TestE2E_ArchiveUploadRejectsTraversal(t *testing.T) {
	h := newHarness(t)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range []struct{ name, body string }{{"ok.txt", "fine"}, {"../evil", "escaped"}} {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(e.body))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	zw.Close()

	parent := t.TempDir()
	msg := h.callToolExpectError(t, "archive_upload", map[string]any{
		"device_id": "e2e-device", "destination": filepath.Join(parent, "dest"), "upload_id": "bad", "offset": 0,
		"content_base64": base64.StdEncoding.EncodeToString(buf.Bytes()), "commit": true,
	})
	if want := `invalid_request: entry name "../evil" contains a .. element`; !strings.Contains(msg, want) {
		t.Fatalf("error = %q, want it to contain %q", msg, want)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Fatalf("parent has %d entries after a rejected archive, want none", len(entries))
	}
}
