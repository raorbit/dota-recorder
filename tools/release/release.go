package main

import (
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// minInstallerSize is the floor below which the installer can't hold OBS and ffmpeg. Uncompressed
// they are about 460 MB and 98 MB, and LZMA can't squeeze them anywhere near 100 MB, while an
// installer built without them is the app exe plus the WebView2 bootstrapper, a few tens of MB.
const minInstallerSize = 100 << 20

var plainVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

type options struct {
	root       string // the repo, for frontend/package.json and the files that repeat its version
	dir        string // the folder holding the installer, checksums.txt and latest.yml
	tag        string // the pushed tag; blank skips the check
	latest     string // the latest published version; blank skips the check
	allowSmall bool
}

// release is what verify found, enough to print the publish command.
type release struct {
	version   string
	installer string // file name
}

// readVersion is the version in frontend/package.json, the one `task package` builds.
func readVersion(root string) (string, error) {
	var pkg struct {
		Version string `json:"version"`
	}
	if err := readJSON(filepath.Join(root, "frontend", "package.json"), &pkg); err != nil {
		return "", err
	}
	if pkg.Version == "" {
		return "", errors.New("frontend/package.json has no version")
	}
	return pkg.Version, nil
}

// writeChecksums writes checksums.txt in dir for version's installer, in the sha256sum format the
// updater reads.
func writeChecksums(dir, version string) (string, error) {
	name := update.InstallerName(version)
	hashed, err := hashFile(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("hash the installer: %w", err)
	}
	path := filepath.Join(dir, update.ChecksumsAssetName)
	if err := os.WriteFile(path, []byte(hashed.sha256+"  "+name+"\n"), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// verify returns every reason the release in opts.dir isn't fit to publish, so one run shows them
// all rather than one per attempt.
func verify(opts options) (release, []string) {
	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	version, err := readVersion(opts.root)
	if err != nil {
		report("read the version: %v", err)
		return release{}, problems
	}
	rel := release{version: version, installer: update.InstallerName(version)}

	parsed, versionOK := parseVersion(version)
	if !versionOK {
		report("frontend/package.json version %q is not a plain MAJOR.MINOR.PATCH release; the updater ignores pre-releases", version)
	}
	problems = append(problems, versionMismatches(opts.root, version)...)

	if strings.ContainsFunc(rel.installer, func(r rune) bool { return r == ' ' || r == '\t' }) {
		report("the installer name %q has a space, which GitHub renames on upload so the updater can't find it", rel.installer)
	}

	installerPath := filepath.Join(opts.dir, rel.installer)
	var actual *digests // nil when there is no installer to compare the other two files with
	if info, err := os.Stat(installerPath); err != nil {
		report("the installer the updater looks for is missing: %s", installerPath)
	} else {
		if !opts.allowSmall && info.Size() < minInstallerSize {
			report("the installer is %d MB, under the %d MB floor, so it can't hold OBS and ffmpeg; run `task fetch` and package again",
				info.Size()>>20, minInstallerSize>>20)
		}
		if hashed, err := hashFile(installerPath); err != nil {
			report("hash the installer: %v", err)
		} else {
			actual = &hashed
		}
	}

	sumsPath := filepath.Join(opts.dir, update.ChecksumsAssetName)
	if body, err := os.ReadFile(sumsPath); err != nil {
		report("%s is missing: %s; run `task release:checksums`", update.ChecksumsAssetName, sumsPath)
	} else if digest, err := update.ChecksumFor(body, rel.installer); err != nil {
		report("the updater can't use %s: %v", update.ChecksumsAssetName, err)
	} else if actual != nil && digest != actual.sha256 {
		report("%s says %s for %s, but the installer's SHA-256 is %s; they are from different builds",
			update.ChecksumsAssetName, digest, rel.installer, actual.sha256)
	}

	ymlPath := filepath.Join(opts.dir, latestYMLName)
	if body, err := os.ReadFile(ymlPath); err != nil {
		report("%s is missing: %s; run `task release:checksums`", latestYMLName, ymlPath)
	} else if yml, err := parseLatestYML(body); err != nil {
		report("%s is not the file `task release:checksums` writes: %v", latestYMLName, err)
	} else {
		problems = append(problems, yml.mismatches(rel, actual)...)
	}

	if opts.tag != "" && opts.tag != "v"+version {
		report("the tag %q is not v%s, the version in frontend/package.json", opts.tag, version)
	}

	if opts.latest != "" {
		latest, ok := parseVersion(strings.TrimPrefix(opts.latest, "v"))
		switch {
		case !ok:
			report("the latest published version %q is not MAJOR.MINOR.PATCH", opts.latest)
		case versionOK && compareVersions(parsed, latest) <= 0:
			report("version %s is not newer than the latest published release %s, so no installed copy would update", version, opts.latest)
		}
	}
	return rel, problems
}

// versionMismatches checks the files that repeat the version. The lockfile is npm's copy, and
// info.json is what Windows shows in the exe's file properties.
func versionMismatches(root, version string) []string {
	var problems []string
	check := func(file, field, got string) {
		if got != version {
			problems = append(problems, fmt.Sprintf("%s %s is %q, not %s", file, field, got, version))
		}
	}

	var lock struct {
		Version  string `json:"version"`
		Packages map[string]struct {
			Version string `json:"version"`
		} `json:"packages"`
	}
	if err := readJSON(filepath.Join(root, "frontend", "package-lock.json"), &lock); err != nil {
		problems = append(problems, err.Error())
	} else {
		check("frontend/package-lock.json", "version", lock.Version)
		check("frontend/package-lock.json", `packages[""].version`, lock.Packages[""].Version)
	}

	var info struct {
		Fixed struct {
			FileVersion    string `json:"file_version"`
			ProductVersion string `json:"product_version"`
		} `json:"fixed"`
		Info map[string]struct {
			FileVersion    string `json:"FileVersion"`
			ProductVersion string `json:"ProductVersion"`
		} `json:"info"`
	}
	if err := readJSON(filepath.Join(root, "build", "windows", "info.json"), &info); err != nil {
		problems = append(problems, err.Error())
	} else {
		check("build/windows/info.json", "fixed.file_version", info.Fixed.FileVersion)
		check("build/windows/info.json", "fixed.product_version", info.Fixed.ProductVersion)
		for _, lang := range slices.Sorted(maps.Keys(info.Info)) {
			check("build/windows/info.json", "info."+lang+".FileVersion", info.Info[lang].FileVersion)
			check("build/windows/info.json", "info."+lang+".ProductVersion", info.Info[lang].ProductVersion)
		}
	}
	return problems
}

// publishCommand publishes the verified release. --verify-tag makes gh refuse a tag that hasn't
// been pushed, rather than creating one on whatever the default branch points at.
func publishCommand(rel release, dir string) string {
	dir = filepath.ToSlash(dir)
	return fmt.Sprintf(`gh release create v%s "%s/%s" "%s/%s" "%s/%s" --verify-tag --title "v%s" --generate-notes`,
		rel.version, dir, rel.installer, dir, update.ChecksumsAssetName, dir, latestYMLName, rel.version)
}

// parseVersion reads a plain release version. Pre-releases and build metadata are refused, as the
// updater never offers them.
func parseVersion(s string) ([3]uint64, bool) {
	var v [3]uint64
	m := plainVersion.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func compareVersions(a, b [3]uint64) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}

// digests are a file's hashes in the forms the two updaters compare: this app's reads the SHA-256 in
// hex from checksums.txt, and electron-updater the SHA-512 in base64 and the size from latest.yml.
type digests struct {
	sha256 string
	sha512 string
	size   int64
}

// hashFile reads the file once for both hashes: the installer is a couple of hundred megabytes.
func hashFile(path string) (digests, error) {
	file, err := os.Open(path)
	if err != nil {
		return digests{}, err
	}
	defer file.Close()
	h256, h512 := sha256.New(), sha512.New()
	size, err := io.Copy(io.MultiWriter(h256, h512), file)
	if err != nil {
		return digests{}, err
	}
	return digests{
		sha256: hex.EncodeToString(h256.Sum(nil)),
		sha512: base64.StdEncoding.EncodeToString(h512.Sum(nil)),
		size:   size,
	}, nil
}

func readJSON(path string, into any) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}
