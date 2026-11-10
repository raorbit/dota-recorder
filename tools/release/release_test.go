package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// newRepo lays out what verify reads: the three files carrying the version, and bin/ holding an
// installer and its checksums.txt.
func newRepo(t *testing.T, version string) options {
	t.Helper()
	root := t.TempDir()
	write(t, filepath.Join(root, "frontend", "package.json"), fmt.Sprintf(`{"name": "x", "version": %q}`, version))
	write(t, filepath.Join(root, "frontend", "package-lock.json"),
		fmt.Sprintf(`{"name": "x", "version": %q, "packages": {"": {"name": "x", "version": %q}}}`, version, version))
	write(t, filepath.Join(root, "build", "windows", "info.json"), fmt.Sprintf(
		`{"fixed": {"file_version": %q, "product_version": %q}, "info": {"0409": {"FileVersion": %q, "ProductVersion": %q}}}`,
		version, version, version, version))
	dir := filepath.Join(root, "bin")
	write(t, filepath.Join(dir, update.InstallerName(version)), "installer bytes for "+version)
	if _, err := writeChecksums(dir, version); err != nil {
		t.Fatalf("writeChecksums: %v", err)
	}
	return options{root: root, dir: dir, allowSmall: true}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wantProblems fails unless verify found exactly one problem per fragment, each fragment in its own.
func wantProblems(t *testing.T, opts options, fragments ...string) {
	t.Helper()
	_, problems := verify(opts)
	if len(problems) != len(fragments) {
		t.Fatalf("got %d problems, want %d:\n  %s", len(problems), len(fragments), strings.Join(problems, "\n  "))
	}
	for i, fragment := range fragments {
		if !strings.Contains(problems[i], fragment) {
			t.Errorf("problem %d = %q, want it to mention %q", i, problems[i], fragment)
		}
	}
}

func TestAGoodReleasePassesAndPrintsThePublishCommand(t *testing.T) {
	opts := newRepo(t, "1.4.0")
	opts.tag = "v1.4.0"
	opts.latest = "1.3.9"

	rel, problems := verify(opts)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := `gh release create v1.4.0 "bin/Dota-2-Recorder-Go-Setup-1.4.0.exe" "bin/checksums.txt" --verify-tag --title "v1.4.0" --generate-notes`
	if got := publishCommand(rel, "bin"); got != want {
		t.Fatalf("command = %s\nwant      %s", got, want)
	}
}

func TestTheChecksumsFileIsAcceptedByTheUpdatersParser(t *testing.T) {
	opts := newRepo(t, "2.0.1")
	installer := []byte("installer bytes for 2.0.1")
	sum := sha256.Sum256(installer)

	body, err := os.ReadFile(filepath.Join(opts.dir, update.ChecksumsAssetName))
	if err != nil {
		t.Fatal(err)
	}
	if want := hex.EncodeToString(sum[:]) + "  Dota-2-Recorder-Go-Setup-2.0.1.exe\n"; string(body) != want {
		t.Fatalf("checksums.txt = %q, want %q", body, want)
	}
	got, err := update.ChecksumFor(body, update.InstallerName("2.0.1"))
	if err != nil || got != hex.EncodeToString(sum[:]) {
		t.Fatalf("ChecksumFor = %q, %v", got, err)
	}
}

func TestChecksumsNeedsTheInstaller(t *testing.T) {
	if _, err := writeChecksums(t.TempDir(), "1.0.0"); err == nil {
		t.Fatal("no error for a missing installer")
	}
}

func TestAVersionThatIsNotAPlainReleaseIsReported(t *testing.T) {
	for _, version := range []string{"1.0.0-beta.1", "1.0.0+build.5", "1.0", "01.0.0", "v1.0.0"} {
		t.Run(version, func(t *testing.T) {
			wantProblems(t, newRepo(t, version), "not a plain MAJOR.MINOR.PATCH")
		})
	}
}

func TestAnInstallerNameWithASpaceIsReported(t *testing.T) {
	// The updater's parser splits on whitespace, so it can't read the line for such a name either.
	wantProblems(t, newRepo(t, "1.0.0 rc"), "not a plain MAJOR.MINOR.PATCH", "has a space", "no checksum entry")
}

func TestAMissingInstallerIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	if err := os.Remove(filepath.Join(opts.dir, update.InstallerName("1.0.0"))); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "installer the updater looks for is missing")
}

func TestAnInstallerUnderAnotherNameIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	from := filepath.Join(opts.dir, update.InstallerName("1.0.0"))
	if err := os.Rename(from, filepath.Join(opts.dir, "Dota 2 Recorder (Go) Setup 1.0.0.exe")); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "installer the updater looks for is missing")
}

func TestAMissingChecksumsFileIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	if err := os.Remove(filepath.Join(opts.dir, update.ChecksumsAssetName)); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "checksums.txt is missing")
}

func TestAChecksumsFileWithoutTheInstallersLineIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.ChecksumsAssetName), strings.Repeat("ab", 32)+"  Dota-2-Recorder-Go-Setup-0.9.0.exe\n")
	wantProblems(t, opts, "no checksum entry")
}

func TestAMalformedChecksumIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.ChecksumsAssetName), "abc  Dota-2-Recorder-Go-Setup-1.0.0.exe\n")
	wantProblems(t, opts, "malformed SHA-256")
}

func TestAChecksumThatDoesNotMatchTheInstallerIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.InstallerName("1.0.0")), "a rebuilt installer")
	wantProblems(t, opts, "from different builds")
}

func TestASmallInstallerIsReportedUnlessAllowed(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	opts.allowSmall = false
	wantProblems(t, opts, "under the 100 MB floor")
}

func TestATagThatIsNotTheVersionIsReported(t *testing.T) {
	for _, tag := range []string{"v1.0.1", "1.0.0", "v1.0.0-rc.1"} {
		opts := newRepo(t, "1.0.0")
		opts.tag = tag
		wantProblems(t, opts, "is not v1.0.0")
	}
}

func TestAVersionThatIsNotNewerThanTheLatestIsReported(t *testing.T) {
	for _, latest := range []string{"1.2.0", "v1.2.0", "1.10.0", "2.0.0"} {
		opts := newRepo(t, "1.2.0")
		opts.latest = latest
		wantProblems(t, opts, "is not newer than the latest published release")
	}
}

func TestAVersionNewerThanTheLatestPasses(t *testing.T) {
	for _, latest := range []string{"1.9.0", "v1.9.9", "0.20.0"} {
		opts := newRepo(t, "1.10.0")
		opts.latest = latest
		wantProblems(t, opts)
	}
}

func TestALatestThatIsNotAVersionIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	opts.latest = "latest"
	wantProblems(t, opts, "is not MAJOR.MINOR.PATCH")
}

func TestAFileThatRepeatsAnOlderVersionIsReported(t *testing.T) {
	opts := newRepo(t, "1.1.0")
	write(t, filepath.Join(opts.root, "build", "windows", "info.json"),
		`{"fixed": {"file_version": "1.0.0", "product_version": "1.1.0"}, "info": {"0409": {"FileVersion": "1.1.0", "ProductVersion": "1.0.0"}}}`)
	wantProblems(t, opts, "fixed.file_version", "info.0409.ProductVersion")
}

func TestSeveralProblemsAreReportedTogether(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.InstallerName("1.0.0")), "a rebuilt installer")
	opts.allowSmall = false
	opts.tag = "v1.0.1"
	opts.latest = "1.0.0"
	wantProblems(t, opts,
		"under the 100 MB floor",
		"from different builds",
		"is not v1.0.0",
		"is not newer than the latest published release",
	)
}

func TestAMissingPackageJSONStopsEarly(t *testing.T) {
	_, problems := verify(options{root: t.TempDir(), dir: t.TempDir()})
	if len(problems) != 1 || !strings.Contains(problems[0], "read the version") {
		t.Fatalf("problems = %v", problems)
	}
}
