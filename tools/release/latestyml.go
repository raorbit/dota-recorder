package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// latestYMLName is the file electron-updater asks a GitHub release for. This app's own updater never
// reads it. 0.1.x updates through electron-updater, so the release that hands its installs over to
// this app has to carry one, and so does every release after it for as long as a 0.1.x install may
// still come online: electron-updater reads the file from whichever release is the latest.
const latestYMLName = "latest.yml"

// releaseDateLayout is JavaScript's Date.toISOString, which electron-builder writes.
const releaseDateLayout = "2006-01-02T15:04:05.000Z"

// latestYML is the file as electron-builder writes it for an NSIS installer: the installer once
// under files, and again in the two top-level fields older electron-updaters read.
type latestYML struct {
	version     string
	url         string // files[0].url, a file name beside latest.yml in the release
	sha512      string // files[0].sha512, base64
	size        int64
	path        string // the older copy of url
	pathSHA512  string // the older copy of sha512
	releaseDate string
	// staging is the share of 0.1.x installs, in percent, that are offered this release: 1 to 99,
	// or 0 for all of them, which leaves the line out.
	staging int
}

// stagingField is the optional last line. electron-updater gives each install an id of its own when
// it first checks, and takes the release only when that id falls under the percentage (6.8.9,
// AppUpdater.isStagingMatch). The same installs stay under it as it is raised, so a release can be
// published to a few and widened by uploading latest.yml again with a higher number. This app's own
// updater never reads the file, so the number holds back 0.1.x installs only.
const stagingField = "stagingPercentage: "

// latestYMLFields are the lines of the file in order. The reader accepts this layout and no other,
// so a file that passes it is one whose shape has been run through electron-updater's own parser.
var latestYMLFields = []string{
	"version: ",
	"files:",
	"  - url: ",
	"    sha512: ",
	"    size: ",
	"path: ",
	"sha512: ",
	"releaseDate: ",
}

func (y latestYML) String() string {
	text := fmt.Sprintf("version: %s\nfiles:\n  - url: %s\n    sha512: %s\n    size: %d\npath: %s\nsha512: %s\nreleaseDate: '%s'\n",
		y.version, y.url, y.sha512, y.size, y.path, y.pathSHA512, y.releaseDate)
	if y.staging > 0 {
		text += fmt.Sprintf("%s%d\n", stagingField, y.staging)
	}
	return text
}

// writeLatestYML writes latest.yml in dir for version's installer. staging is the percentage of
// 0.1.x installs to offer it to, or 0 for all of them.
func writeLatestYML(dir, version string, now time.Time, staging int) (string, error) {
	if staging < 0 || staging > 99 {
		return "", fmt.Errorf("a staging percentage is 1 to 99, or 0 for everyone, not %d", staging)
	}
	name := update.InstallerName(version)
	hashed, err := hashFile(filepath.Join(dir, name))
	if err != nil {
		return "", fmt.Errorf("hash the installer: %w", err)
	}
	yml := latestYML{
		version:     version,
		url:         name,
		sha512:      hashed.sha512,
		size:        hashed.size,
		path:        name,
		pathSHA512:  hashed.sha512,
		releaseDate: now.UTC().Format(releaseDateLayout),
		staging:     staging,
	}
	path := filepath.Join(dir, latestYMLName)
	if err := os.WriteFile(path, []byte(yml.String()), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// parseLatestYML reads the file writeLatestYML writes.
func parseLatestYML(body []byte) (latestYML, error) {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n"), "\n")
	staging := 0
	if len(lines) == len(latestYMLFields)+1 {
		last := lines[len(lines)-1]
		value, ok := strings.CutPrefix(last, stagingField)
		percent, err := strconv.Atoi(value)
		// A number electron-updater can't read counts as no staging at all, and the release would
		// go to everyone.
		if !ok || err != nil || percent < 1 || percent > 99 || strconv.Itoa(percent) != value {
			return latestYML{}, fmt.Errorf("line %d is %q, not %q and a number from 1 to 99", len(lines), last, strings.TrimRight(stagingField, " "))
		}
		staging = percent
		lines = lines[:len(lines)-1]
	}
	if len(lines) != len(latestYMLFields) {
		return latestYML{}, fmt.Errorf("it has %d lines, not the %d this tool writes, or one more for a staged release", len(lines), len(latestYMLFields))
	}
	values := make([]string, len(lines))
	for i, field := range latestYMLFields {
		value, ok := strings.CutPrefix(lines[i], field)
		if !ok {
			return latestYML{}, fmt.Errorf("line %d is %q, not %q", i+1, lines[i], strings.TrimRight(field, " "))
		}
		if value == "" && strings.HasSuffix(field, " ") {
			return latestYML{}, fmt.Errorf("line %d has no value for %q", i+1, strings.TrimRight(field, " "))
		}
		values[i] = value
	}
	if values[1] != "" {
		return latestYML{}, fmt.Errorf("line 2 is %q, not %q", lines[1], "files:")
	}

	size, err := strconv.ParseInt(values[4], 10, 64)
	if err != nil || size < 0 {
		return latestYML{}, fmt.Errorf("the size %q is not a byte count", values[4])
	}
	// Without the quotes YAML reads a timestamp rather than a string.
	date, quoted := unquoteSingle(values[7])
	if !quoted {
		return latestYML{}, errors.New("the releaseDate is not in single quotes")
	}
	if _, err := time.Parse(releaseDateLayout, date); err != nil {
		return latestYML{}, fmt.Errorf("the releaseDate %q is not a UTC time with milliseconds", date)
	}
	return latestYML{
		version:     values[0],
		url:         values[2],
		sha512:      values[3],
		size:        size,
		path:        values[5],
		pathSHA512:  values[6],
		releaseDate: date,
		staging:     staging,
	}, nil
}

func unquoteSingle(s string) (string, bool) {
	if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
		return "", false
	}
	return s[1 : len(s)-1], true
}

// mismatches lists where the file disagrees with the release being verified. hashed is the
// installer in the same folder, or nil when there isn't one to compare with.
func (y latestYML) mismatches(rel release, hashed *digests) []string {
	var problems []string
	if y.version != rel.version {
		problems = append(problems, fmt.Sprintf("%s is for version %q, not %s", latestYMLName, y.version, rel.version))
	}
	if y.url != rel.installer || y.path != rel.installer {
		problems = append(problems, fmt.Sprintf("%s names %q and %q, not %s, so a 0.1.x install would ask the release for a file it doesn't have",
			latestYMLName, y.url, y.path, rel.installer))
	}
	if y.sha512 != y.pathSHA512 {
		problems = append(problems, fmt.Sprintf("%s gives two different SHA-512s for the one installer", latestYMLName))
	} else if hashed != nil && (y.sha512 != hashed.sha512 || y.size != hashed.size) {
		problems = append(problems, fmt.Sprintf("%s says SHA-512 %s and %d bytes for %s, but the installer has %s and %d; they are from different builds",
			latestYMLName, y.sha512, y.size, rel.installer, hashed.sha512, hashed.size))
	}
	return problems
}
