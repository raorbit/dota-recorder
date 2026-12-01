package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// builtAt is when the test releases were built, for latest.yml's releaseDate.
var builtAt = time.Date(2026, 11, 8, 6, 25, 55, 411_000_000, time.UTC)

// newRepo lays out what verify reads: the three files carrying the version, and bin/ holding an
// installer, its checksums.txt and its latest.yml.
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
	if _, err := writeLatestYML(dir, version, builtAt, 0); err != nil {
		t.Fatalf("writeLatestYML: %v", err)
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
	want := `gh release create v1.4.0 "bin/Dota-2-Recorder-Setup-1.4.0.exe" "bin/checksums.txt" "bin/latest.yml" --verify-tag --title "v1.4.0" --generate-notes`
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
	if want := hex.EncodeToString(sum[:]) + "  Dota-2-Recorder-Setup-2.0.1.exe\n"; string(body) != want {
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
	if err := os.Rename(from, filepath.Join(opts.dir, "Dota 2 Recorder Setup 1.0.0.exe")); err != nil {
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
	write(t, filepath.Join(opts.dir, update.ChecksumsAssetName), strings.Repeat("ab", 32)+"  Dota-2-Recorder-Setup-0.9.0.exe\n")
	wantProblems(t, opts, "no checksum entry")
}

func TestAMalformedChecksumIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.ChecksumsAssetName), "abc  Dota-2-Recorder-Setup-1.0.0.exe\n")
	wantProblems(t, opts, "malformed SHA-256")
}

func TestAChecksumThatDoesNotMatchTheInstallerIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.InstallerName("1.0.0")), "a rebuilt installer")
	if _, err := writeLatestYML(opts.dir, "1.0.0", builtAt, 0); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "checksums.txt says")
}

func TestLatestYMLIsWhatElectronBuilderWrites(t *testing.T) {
	opts := newRepo(t, "2.0.1")
	sum := sha512.Sum512([]byte("installer bytes for 2.0.1"))
	digest := base64.StdEncoding.EncodeToString(sum[:])

	body, err := os.ReadFile(filepath.Join(opts.dir, latestYMLName))
	if err != nil {
		t.Fatal(err)
	}
	// The layout of the latest.yml in 0.1.20's release, field for field.
	want := "version: 2.0.1\n" +
		"files:\n" +
		"  - url: Dota-2-Recorder-Setup-2.0.1.exe\n" +
		"    sha512: " + digest + "\n" +
		"    size: 25\n" +
		"path: Dota-2-Recorder-Setup-2.0.1.exe\n" +
		"sha512: " + digest + "\n" +
		"releaseDate: '2026-11-08T06:25:55.411Z'\n"
	if string(body) != want {
		t.Fatalf("latest.yml =\n%s\nwant\n%s", body, want)
	}
}

func TestLatestYMLNeedsTheInstaller(t *testing.T) {
	if _, err := writeLatestYML(t.TempDir(), "1.0.0", builtAt, 0); err == nil {
		t.Fatal("no error for a missing installer")
	}
}

func TestAMissingLatestYMLIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	if err := os.Remove(filepath.Join(opts.dir, latestYMLName)); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "latest.yml is missing")
}

func TestALatestYMLThatDoesNotMatchTheInstallerIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.InstallerName("1.0.0")), "a rebuilt installer")
	if _, err := writeChecksums(opts.dir, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "latest.yml says SHA-512")
}

// A rebuilt installer of the same length still has to be caught, by the hash alone.
func TestALatestYMLWithTheRightSizeAndTheWrongHashIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	write(t, filepath.Join(opts.dir, update.InstallerName("1.0.0")), "INSTALLER BYTES FOR 1.0.0")
	if _, err := writeChecksums(opts.dir, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	wantProblems(t, opts, "latest.yml says SHA-512")
}

func TestALatestYMLFromAnotherReleaseIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	older := newRepo(t, "0.9.0")
	body, err := os.ReadFile(filepath.Join(older.dir, latestYMLName))
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(opts.dir, latestYMLName), string(body))
	wantProblems(t, opts, `is for version "0.9.0"`, "would ask the release for a file it doesn't have", "latest.yml says SHA-512")
}

func TestALatestYMLWhoseTwoHashesDisagreeIsReported(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	edit(t, filepath.Join(opts.dir, latestYMLName), func(lines []string) {
		lines[6] = "sha512: " + base64.StdEncoding.EncodeToString(make([]byte, 64))
	})
	wantProblems(t, opts, "two different SHA-512s")
}

func TestALatestYMLInAnotherShapeIsReported(t *testing.T) {
	cases := map[string]func(lines []string){
		"the date unquoted":    func(lines []string) { lines[7] = "releaseDate: 2026-11-08T06:25:55.411Z" },
		"a date without ms":    func(lines []string) { lines[7] = "releaseDate: '2026-11-08T06:25:55Z'" },
		"no size":              func(lines []string) { lines[4] = "    size: " },
		"a size in megabytes":  func(lines []string) { lines[4] = "    size: 170MB" },
		"the fields reordered": func(lines []string) { lines[5], lines[6] = lines[6], lines[5] },
		"an inline file list":  func(lines []string) { lines[1] = "files: []" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			opts := newRepo(t, "1.0.0")
			edit(t, filepath.Join(opts.dir, latestYMLName), change)
			wantProblems(t, opts, "latest.yml is not the file")
		})
	}
	t.Run("a line dropped", func(t *testing.T) {
		opts := newRepo(t, "1.0.0")
		write(t, filepath.Join(opts.dir, latestYMLName), "version: 1.0.0\n")
		wantProblems(t, opts, "it has 1 lines")
	})
}

// edit rewrites a file through its lines, numbered from 0.
func edit(t *testing.T, path string, change func(lines []string)) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	change(lines)
	write(t, path, strings.Join(lines, "\n")+"\n")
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
		"checksums.txt says",
		"latest.yml says SHA-512",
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

// A staged release is the same file with one more line, which electron-updater reads as the share of
// installs to offer the release to. It is how the first release that reaches 0.1.x installs can go
// to a few of them first.
func TestAStagedLatestYMLEndsWithThePercentage(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	if _, err := writeLatestYML(opts.dir, "1.0.0", builtAt, 10); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(filepath.Join(opts.dir, latestYMLName))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	if len(lines) != len(latestYMLFields)+1 || lines[len(lines)-1] != "stagingPercentage: 10" {
		t.Fatalf("latest.yml =\n%s\nwant the usual lines and then the percentage", body)
	}
	if !strings.HasPrefix(lines[len(lines)-2], "releaseDate: ") {
		t.Errorf("the line before the percentage is %q, want the usual last one", lines[len(lines)-2])
	}
	parsed, err := parseLatestYML(body)
	if err != nil || parsed.staging != 10 {
		t.Fatalf("read back staging %d, %v, want 10", parsed.staging, err)
	}
	if _, problems := verify(opts); len(problems) != 0 {
		t.Errorf("a staged release fails verification: %q", problems)
	}
}

// A number electron-updater can't read counts as no staging at all there, and the release would go
// to everyone, so nothing but 1 to 99 written plainly passes.
func TestAStagingPercentageThatWouldNotHoldAnyoneBackIsReported(t *testing.T) {
	for name, line := range map[string]string{
		"a word":         "stagingPercentage: ten",
		"zero":           "stagingPercentage: 0",
		"a hundred":      "stagingPercentage: 100",
		"a leading zero": "stagingPercentage: 010",
		"a fraction":     "stagingPercentage: 0.1",
		"a percent sign": "stagingPercentage: 10%",
		"another key":    "stagingPercent: 10",
	} {
		t.Run(name, func(t *testing.T) {
			opts := newRepo(t, "1.0.0")
			path := filepath.Join(opts.dir, latestYMLName)
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			write(t, path, string(body)+line+"\n")
			wantProblems(t, opts, "latest.yml is not the file")
		})
	}
}

func TestOnlyAPercentageThatHoldsSomeoneBackIsWritten(t *testing.T) {
	opts := newRepo(t, "1.0.0")
	for _, staging := range []int{-1, 100, 250} {
		if _, err := writeLatestYML(opts.dir, "1.0.0", builtAt, staging); err == nil {
			t.Errorf("wrote a latest.yml with stagingPercentage %d", staging)
		}
	}
}
