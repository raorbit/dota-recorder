package fetch

import (
	"archive/zip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	archive := zip.NewWriter(file)
	for name, body := range entries {
		entry, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnzipExtractsNestedFiles(t *testing.T) {
	dest := t.TempDir()
	if err := Unzip(writeZip(t, map[string]string{"bin/64bit/obs64.exe": "binary"}), dest); err != nil {
		t.Fatalf("Unzip: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "bin", "64bit", "obs64.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "binary" {
		t.Fatalf("content = %q", got)
	}
}

func TestUnzipRefusesAnEntryThatEscapes(t *testing.T) {
	parent := t.TempDir()
	dest := filepath.Join(parent, "out")
	err := Unzip(writeZip(t, map[string]string{"../evil.txt": "x"}), dest)
	if err == nil {
		t.Fatal("Unzip accepted an entry that escapes the destination")
	}
	if Exists(filepath.Join(parent, "evil.txt")) {
		t.Fatal("the escaping entry was written")
	}
}

func TestVerifySHA256AcceptsTheRightHashInAnyCase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	const sum = "2CF24DBA5FB0A30E26E83B2AC5B9E29E1B161E5C1FA7425E73043362938B9824"
	if err := VerifySHA256(path, sum); err != nil {
		t.Fatalf("VerifySHA256: %v", err)
	}
	if !Exists(path) {
		t.Fatal("a verified file was deleted")
	}
}

func TestVerifySHA256DeletesAFileThatDoesNotMatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := VerifySHA256(path, strings.Repeat("0", 64))
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err = %v, want a sha256 mismatch", err)
	}
	if Exists(path) {
		t.Fatal("the bad download was left in place")
	}
}

func TestDownloadSavesTheBodyAndSendsHeaders(t *testing.T) {
	var agent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte("payload"))
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "file")
	if err := Download(server.URL, path, map[string]string{"User-Agent": "test-agent"}); err != nil {
		t.Fatalf("Download: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "payload" {
		t.Fatalf("content = %q", got)
	}
	if agent != "test-agent" {
		t.Fatalf("User-Agent = %q", agent)
	}
}

func TestDownloadLeavesNothingBehindOnAnErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := Download(server.URL, path, nil); err == nil {
		t.Fatal("Download succeeded on a 404")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("left files behind: %v", entries)
	}
}
