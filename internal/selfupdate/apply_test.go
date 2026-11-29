package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func buildTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("WriteHeader: %v", err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func TestExtractBinary(t *testing.T) {
	archive := buildTarGz(t, map[string][]byte{
		"command-relay-agent": []byte("new binary contents"),
		"README.md":           []byte("ignore me"),
	})

	data, err := extractBinary(archive, "command-relay-agent_Linux_x86_64.tar.gz", "command-relay-agent")
	if err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	if string(data) != "new binary contents" {
		t.Errorf("extractBinary data = %q", data)
	}
}

func TestExtractBinary_NotFound(t *testing.T) {
	archive := buildTarGz(t, map[string][]byte{"README.md": []byte("x")})
	if _, err := extractBinary(archive, "command-relay-agent_Linux_x86_64.tar.gz", "command-relay-agent"); err == nil {
		t.Error("extractBinary: want error when binary missing from archive, got nil")
	}
}

func buildZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip Create: %v", err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatalf("zip Write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	return buf.Bytes()
}

func TestExtractBinary_Zip(t *testing.T) {
	archive := buildZip(t, map[string][]byte{
		"command-relay-agent.exe": []byte("windows binary contents"),
		"README.md":               []byte("ignore me"),
	})

	data, err := extractBinary(archive, "command-relay-agent_Windows_x86_64.zip", "command-relay-agent.exe")
	if err != nil {
		t.Fatalf("extractBinary: %v", err)
	}
	if string(data) != "windows binary contents" {
		t.Errorf("extractBinary data = %q", data)
	}
}

func TestExtractBinary_ZipNotFound(t *testing.T) {
	archive := buildZip(t, map[string][]byte{"README.md": []byte("x")})
	_, err := extractBinary(archive, "command-relay-agent_Windows_x86_64.zip", "command-relay-agent.exe")
	if want := `selfupdate: "command-relay-agent.exe" not found in archive`; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestExtractBinary_ZipRejectsCorruptArchive(t *testing.T) {
	if _, err := extractBinary([]byte("not a zip"), "x.zip", "command-relay-agent.exe"); err == nil {
		t.Fatal("expected an error for corrupt zip data")
	}
}

func TestExtractBinary_RejectsUnknownFormat(t *testing.T) {
	_, err := extractBinary(nil, "command-relay-agent.7z", "command-relay-agent")
	if want := `selfupdate: unsupported archive format "command-relay-agent.7z"`; err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestDownloadAsset_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	if _, err := downloadAsset(context.Background(), srv.Client(), srv.URL); err == nil {
		t.Error("downloadAsset: want error for non-200 status, got nil")
	}
}
