package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func serveBytes(t *testing.T, body []byte) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestADownloadIsVerifiedAndReportsProgress(t *testing.T) {
	body := bytes.Repeat([]byte("installer"), 50_000)
	srv, _ := serveBytes(t, body)
	dir := t.TempDir()
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf(body)}

	var progress []int
	path, err := d.fetch(context.Background(), rel, func(p int) { progress = append(progress, p) })
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(dir, InstallerName("1.3.0")) {
		t.Fatalf("path = %q", path)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, body) {
		t.Fatal("the file on disk is not what was served")
	}
	if fileExists(path + partialSuffix) {
		t.Fatal("the partial file was left behind")
	}
	if len(progress) < 2 || progress[len(progress)-1] != 100 {
		t.Fatalf("progress = %v, want rising reports ending at 100", progress)
	}
	for i := 1; i < len(progress); i++ {
		if progress[i] <= progress[i-1] {
			t.Fatalf("progress went backwards or repeated: %v", progress)
		}
	}
}

func TestAChecksumMismatchDeletesTheDownload(t *testing.T) {
	body := []byte("tampered installer")
	srv, _ := serveBytes(t, body)
	dir := t.TempDir()
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf([]byte("the real one"))}

	_, err := d.fetch(context.Background(), rel, func(int) {})
	if !errors.Is(err, errChecksumMismatch) {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("left %d files behind", len(entries))
	}
}

func TestAVerifiedDownloadIsReused(t *testing.T) {
	body := []byte("installer already here")
	srv, hits := serveBytes(t, body)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, InstallerName("1.3.0")), body, 0o644); err != nil {
		t.Fatal(err)
	}
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf(body)}

	var progress []int
	if _, err := d.fetch(context.Background(), rel, func(p int) { progress = append(progress, p) }); err != nil {
		t.Fatal(err)
	}
	if *hits != 0 {
		t.Fatalf("downloaded again (%d requests)", *hits)
	}
	if len(progress) != 1 || progress[0] != 100 {
		t.Fatalf("progress = %v, want [100]", progress)
	}
}

func TestADamagedExistingFileIsDownloadedAgain(t *testing.T) {
	body := []byte("the good installer")
	srv, hits := serveBytes(t, body)
	dir := t.TempDir()
	path := filepath.Join(dir, InstallerName("1.3.0"))
	if err := os.WriteFile(path, []byte("half a file"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf(body)}

	if _, err := d.fetch(context.Background(), rel, func(int) {}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if *hits != 1 || !bytes.Equal(got, body) {
		t.Fatalf("hits = %d, file = %q", *hits, got)
	}
}

func TestANewInstallerReplacesOlderOnes(t *testing.T) {
	body := []byte("1.3.0")
	srv, _ := serveBytes(t, body)
	dir := t.TempDir()
	for _, name := range []string{InstallerName("1.2.0"), InstallerName("1.1.0") + partialSuffix, "unrelated.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf(body)}
	if _, err := d.fetch(context.Background(), rel, func(int) {}); err != nil {
		t.Fatal(err)
	}

	var names []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 2 || !fileExists(filepath.Join(dir, InstallerName("1.3.0"))) || !fileExists(filepath.Join(dir, "unrelated.txt")) {
		t.Fatalf("left %v, want only the new installer and the unrelated file", names)
	}
}

func TestACancelledDownloadLeavesNoFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000000")
		_, _ = w.Write(make([]byte, 1000))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	d := &downloader{client: srv.Client(), dir: dir}
	rel := &release{Version: "1.3.0", InstallerName: InstallerName("1.3.0"), InstallerURL: srv.URL, SHA256: digestOf(nil)}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := d.fetch(ctx, rel, func(int) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want cancelled", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("left %d files behind", len(entries))
	}
}

func TestAnInstallerNameWithAPathIsRefused(t *testing.T) {
	d := &downloader{client: http.DefaultClient, dir: t.TempDir()}
	for _, name := range []string{"", `..\evil.exe`, "../evil.exe", `C:\evil.exe`, "sub/evil.exe"} {
		if _, err := d.fetch(context.Background(), &release{InstallerName: name}, func(int) {}); err == nil {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestVerifyFileTellsAMissingFileFromABadOne(t *testing.T) {
	dir := t.TempDir()
	if err := verifyFile(filepath.Join(dir, "absent.exe"), digestOf(nil)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: err = %v", err)
	}
	path := filepath.Join(dir, "x.exe")
	_ = os.WriteFile(path, []byte("abc"), 0o644)
	if err := verifyFile(path, digestOf([]byte("abc"))); err != nil {
		t.Fatalf("matching file: err = %v", err)
	}
	if err := verifyFile(path, digestOf([]byte("abd"))); !errors.Is(err, errChecksumMismatch) {
		t.Fatalf("different file: err = %v", err)
	}
}
