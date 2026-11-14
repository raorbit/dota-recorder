package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// partialSuffix marks a download still in flight, so a half-written file is never mistaken for an
// installer.
const partialSuffix = ".part"

// defaultStallTimeout is how long a download may go without a single byte arriving.
const defaultStallTimeout = time.Minute

// errChecksumMismatch means the bytes on disk aren't the ones the release's checksums.txt names.
var errChecksumMismatch = errors.New("checksum mismatch")

// errStalled means the download stopped delivering bytes and was given up.
var errStalled = errors.New("the download stalled")

// downloader streams installers into one directory.
type downloader struct {
	client *http.Client
	dir    string
	// stallTimeout defaults to defaultStallTimeout. Tests shorten it.
	stallTimeout time.Duration
}

// fetch puts rel's installer in the download directory and returns its path. An installer already
// there that verifies is reused. Anything that fails verification is deleted.
func (d *downloader) fetch(ctx context.Context, rel *release, progress func(percent int)) (string, error) {
	if rel.InstallerName == "" || filepath.Base(rel.InstallerName) != rel.InstallerName || strings.ContainsAny(rel.InstallerName, `/\:`) {
		return "", fmt.Errorf("refusing installer name %q", rel.InstallerName)
	}
	if err := os.MkdirAll(d.dir, 0o755); err != nil {
		return "", fmt.Errorf("create the download folder: %w", err)
	}
	final := filepath.Join(d.dir, rel.InstallerName)
	if err := verifyFile(final, rel.SHA256); err == nil {
		progress(100)
		return final, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		// A stale or damaged copy: start over.
		_ = os.Remove(final)
	}

	partial := final + partialSuffix
	if err := d.stream(ctx, rel, partial, progress); err != nil {
		_ = os.Remove(partial)
		return "", err
	}
	if err := os.Rename(partial, final); err != nil {
		_ = os.Remove(partial)
		return "", fmt.Errorf("move the downloaded installer into place: %w", err)
	}
	d.removeOthers(rel.InstallerName)
	return final, nil
}

func (d *downloader) stream(ctx context.Context, rel *release, partial string, progress func(int)) error {
	// A connection that stays open but delivers nothing, as a proxy or a web shield can leave one,
	// would hold io.Copy forever, and the updater checks nothing while a download is in flight. So the
	// request is given up once no byte has arrived for the stall timeout. Every read that brings bytes
	// puts that off again, so a slow line still finishes.
	stall := d.stallTimeout
	if stall <= 0 {
		stall = defaultStallTimeout
	}
	transfer, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer watchdog.Stop()
	failed := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(context.Cause(transfer), errStalled) {
			return fmt.Errorf("download the installer: %w after %s without data", errStalled, stall)
		}
		return fmt.Errorf("download the installer: %w", err)
	}

	req, err := http.NewRequestWithContext(transfer, http.MethodGet, rel.InstallerURL, nil)
	if err != nil {
		return fmt.Errorf("download the installer: %w", err)
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("User-Agent", userAgent)
	resp, err := d.client.Do(req)
	if err != nil {
		return failed(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download the installer: HTTP %d", resp.StatusCode)
	}

	file, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("create the installer file: %w", err)
	}
	total := resp.ContentLength
	if total <= 0 {
		total = rel.InstallerSize
	}
	hash := sha256.New()
	counter := &progressWriter{total: total, report: progress, last: -1}
	body := &stallReader{body: resp.Body, watchdog: watchdog, stall: stall}
	_, copyErr := io.Copy(io.MultiWriter(file, hash, counter), body)
	closeErr := file.Close()
	if copyErr != nil {
		return failed(copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("write the installer file: %w", closeErr)
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != rel.SHA256 {
		return fmt.Errorf("the downloaded %s failed verification: %w (got %s, want %s)", rel.InstallerName, errChecksumMismatch, got, rel.SHA256)
	}
	counter.finish()
	return nil
}

// removeOthers deletes installers of other versions and abandoned partial downloads. It runs only
// after a new installer is in place, because until then the previous one is the fallback.
func (d *downloader) removeOthers(keep string) {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == keep || !strings.HasPrefix(name, installerPrefix) {
			continue
		}
		if strings.HasSuffix(name, installerSuffix) || strings.HasSuffix(name, installerSuffix+partialSuffix) {
			_ = os.Remove(filepath.Join(d.dir, name))
		}
	}
}

// verifyFile checks path's SHA-256 against want (hex). A missing file reports os.ErrNotExist.
func verifyFile(path, want string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); !strings.EqualFold(got, want) {
		return fmt.Errorf("%s: %w", filepath.Base(path), errChecksumMismatch)
	}
	return nil
}

// stallReader puts the stall watchdog off each time bytes arrive.
type stallReader struct {
	body     io.Reader
	watchdog *time.Timer
	stall    time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	n, err := s.body.Read(p)
	if n > 0 {
		s.watchdog.Reset(s.stall)
	}
	return n, err
}

// progressWriter turns byte counts into whole-percent reports, one per change.
type progressWriter struct {
	total   int64
	written int64
	last    int
	report  func(int)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.written += int64(len(b))
	if p.total > 0 {
		pct := int(p.written * 100 / p.total)
		// The last percent waits for verification.
		if pct > 99 {
			pct = 99
		}
		if pct != p.last {
			p.last = pct
			p.report(pct)
		}
	}
	return len(b), nil
}

func (p *progressWriter) finish() {
	if p.last != 100 {
		p.last = 100
		p.report(100)
	}
}
