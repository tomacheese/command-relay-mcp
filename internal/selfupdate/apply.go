package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// maxAssetBytes bounds every downloaded/decompressed self-update asset
// (release archive, checksums.txt, extracted binary). A generous ceiling
// for one Go binary, chosen to reject a decompression bomb or a stalled/
// oversized response before it can exhaust memory.
const maxAssetBytes = 100 << 20 // 100MiB

// extractBinary returns the contents of the regular file named name at the
// root of a release archive. The archive format follows archiveName: GoReleaser
// publishes tar.gz for Linux and zip for Windows (archives.wrap_in_directory
// defaults to false, so the binary sits at the archive root).
func extractBinary(archive []byte, archiveName, name string) ([]byte, error) {
	switch {
	case strings.HasSuffix(archiveName, ".zip"):
		return extractZip(archive, name)
	case strings.HasSuffix(archiveName, ".tar.gz"):
		return extractTarGz(archive, name)
	default:
		return nil, fmt.Errorf("selfupdate: unsupported archive format %q", archiveName)
	}
}

func extractTarGz(tarGzData []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tarGzData))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: open gzip: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("selfupdate: read tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == name {
			if hdr.Size > maxAssetBytes {
				return nil, fmt.Errorf("selfupdate: %q in archive exceeds %d byte limit", name, maxAssetBytes)
			}
			return io.ReadAll(io.LimitReader(tr, maxAssetBytes+1))
		}
	}
	return nil, fmt.Errorf("selfupdate: %q not found in archive", name)
}

func extractZip(zipData []byte, name string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: open zip: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || filepath.Base(f.Name) != name {
			continue
		}
		if f.UncompressedSize64 > maxAssetBytes {
			return nil, fmt.Errorf("selfupdate: %q in archive exceeds %d byte limit", name, maxAssetBytes)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("selfupdate: open %q in zip: %w", name, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxAssetBytes+1))
		if err != nil {
			return nil, fmt.Errorf("selfupdate: read %q in zip: %w", name, err)
		}
		if len(data) > maxAssetBytes {
			return nil, fmt.Errorf("selfupdate: %q in archive exceeds %d byte limit", name, maxAssetBytes)
		}
		return data, nil
	}
	return nil, fmt.Errorf("selfupdate: %q not found in archive", name)
}

// executablePath resolves the path of the running binary. It is a
// package variable (wrapping os.Executable) so tests can point
// checkOnce at a scratch file instead of the real test binary.
var executablePath = os.Executable

func downloadAsset(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("selfupdate: GET %s: unexpected status %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAssetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAssetBytes {
		return nil, fmt.Errorf("selfupdate: GET %s: response exceeds %d byte limit", url, maxAssetBytes)
	}
	return data, nil
}

func applyUpdate(ctx context.Context, client *http.Client, rel *release) error {
	destPath, err := executablePath()
	if err != nil {
		return fmt.Errorf("selfupdate: resolve running binary path: %w", err)
	}
	if failedVersionBlocks(destPath, rel.TagName) {
		return fmt.Errorf("selfupdate: not updating to %s: an earlier update to it was rolled back", rel.TagName)
	}

	archiveName, err := archiveAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	archiveAsset, err := selectAsset(rel, archiveName)
	if err != nil {
		return err
	}
	checksumsAsset, err := selectChecksumsAsset(rel)
	if err != nil {
		return err
	}

	archiveData, err := downloadAsset(ctx, client, archiveAsset.BrowserDownloadURL)
	if err != nil {
		return fmt.Errorf("selfupdate: download %q: %w", archiveAsset.Name, err)
	}
	checksumsData, err := downloadAsset(ctx, client, checksumsAsset.BrowserDownloadURL)
	if err != nil {
		return fmt.Errorf("selfupdate: download %q: %w", checksumsAsset.Name, err)
	}

	if err := verifySHA256(archiveData, string(checksumsData), archiveAsset.Name); err != nil {
		return err
	}

	binData, err := extractBinary(archiveData, archiveAsset.Name, binaryFileName(runtime.GOOS))
	if err != nil {
		return err
	}

	return installUpdate(destPath, binData)
}
