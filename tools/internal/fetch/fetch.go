// Package fetch is what the build-time download tools share: finding the repo, downloading to a
// file, checking a pinned hash and unpacking a zip.
package fetch

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// RepoRoot walks up from the working directory to the one holding go.mod.
func RepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if Exists(filepath.Join(dir, "go.mod")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("not inside the repository: no go.mod found")
		}
		dir = parent
	}
}

// Env returns the environment variable, or fallback when it isn't set.
func Env(name, fallback string) string {
	if value, ok := os.LookupEnv(name); ok {
		return value
	}
	return fallback
}

// Exists reports whether path exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Download saves url to path. It writes through a .tmp file, so an interrupted run can't leave a
// partial file that a later run would trust.
func Download(url, path string, headers map[string]string) error {
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: %s for %s", response.Status, url)
	}

	tmp := path + ".tmp"
	file, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := io.Copy(file, response.Body); err != nil {
		file.Close()
		return fmt.Errorf("download %s: %w", url, err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// VerifySHA256 checks path against a pinned hash and deletes the file on a mismatch, so the next
// run downloads it again rather than failing forever on a bad cache.
func VerifySHA256(path, want string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	file.Close()
	if err != nil {
		return err
	}
	got := hex.EncodeToString(hash.Sum(nil))
	if strings.EqualFold(got, want) {
		return nil
	}
	os.Remove(path)
	return fmt.Errorf("sha256 mismatch for %s\n  expected %s\n  got      %s\n(deleted the bad download; re-run)",
		filepath.Base(path), want, got)
}

// Unzip extracts the archive into dest, refusing any entry that would land outside it.
func Unzip(archive, dest string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	for _, entry := range reader.File {
		if !filepath.IsLocal(filepath.FromSlash(entry.Name)) {
			return fmt.Errorf("zip entry escapes the destination: %s", entry.Name)
		}
		target := filepath.Join(dest, filepath.FromSlash(entry.Name))
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := ExtractEntry(entry, target); err != nil {
			return err
		}
	}
	return nil
}

// ExtractEntry writes one zip entry to target, creating its parent directories.
func ExtractEntry(entry *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	source, err := entry.Open()
	if err != nil {
		return err
	}
	defer source.Close()
	file, err := os.Create(target)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, source); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
