package update

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	// DefaultFeedBaseURL is GitHub's REST API.
	DefaultFeedBaseURL = "https://api.github.com"

	// ChecksumsAssetName is the release asset holding the installer's SHA-256.
	ChecksumsAssetName = "checksums.txt"

	// installerPrefix and installerSuffix wrap the version in the installer's file name. They must
	// match OutFile in build/windows/installer.nsi.
	installerPrefix = "Dota-2-Recorder-Go-Setup-"
	installerSuffix = ".exe"

	// userAgent is required by GitHub's API. It names the client, never the user.
	userAgent = "dota-recorder-go-updater"

	maxReleaseJSON   = 4 << 20
	maxChecksumsFile = 1 << 20
)

// InstallerName is the installer asset a release must carry for version (no leading "v"). It is the
// OutFile of build/windows/installer.nsi.
func InstallerName(version string) string {
	return installerPrefix + version + installerSuffix
}

// ReleaseNotesURL is the GitHub page for a version's release (tag "v<version>"), or the releases list
// when version is blank. Anything that isn't a plain version also gets the list, so a caller passing
// through text from the window can only ever open one of this repo's release pages.
func ReleaseNotesURL(owner, repo, version string) string {
	base := "https://github.com/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/releases"
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	if version == "" {
		return base
	}
	if _, err := parseSemver(version); err != nil {
		return base
	}
	return base + "/tag/v" + url.PathEscape(version)
}

// release is what the feed offers: a version newer than the running one, its installer and the
// installer's expected digest.
type release struct {
	Version       string
	InstallerName string
	InstallerURL  string
	InstallerSize int64
	SHA256        string // lowercase hex
}

// feed reads GitHub's latest-release JSON.
type feed struct {
	client  *http.Client
	baseURL string
	owner   string
	repo    string
	current semver
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
}

// latest returns the release to offer, or nil when there is nothing newer than the running version.
func (f *feed) latest(ctx context.Context) (*release, error) {
	endpoint := strings.TrimRight(f.baseURL, "/") + "/repos/" + url.PathEscape(f.owner) + "/" + url.PathEscape(f.repo) + "/releases/latest"
	body, status, err := f.get(ctx, endpoint, "application/vnd.github+json", maxReleaseJSON)
	if err != nil {
		return nil, fmt.Errorf("read the release feed: %w", err)
	}
	// GitHub answers 404 while a repo has no published release yet.
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("read the release feed: HTTP %d", status)
	}
	var gh ghRelease
	if err := json.Unmarshal(body, &gh); err != nil {
		return nil, fmt.Errorf("parse the release feed: %w", err)
	}
	return f.pick(ctx, gh)
}

// pick turns the feed's latest release into an offer, or nil when it isn't one.
func (f *feed) pick(ctx context.Context, gh ghRelease) (*release, error) {
	if gh.Draft || gh.Prerelease {
		return nil, nil
	}
	version := strings.TrimPrefix(gh.TagName, "v")
	v, err := parseSemver(version)
	if err != nil {
		return nil, fmt.Errorf("the latest release's tag %q is not a version: %w", gh.TagName, err)
	}
	if v.isPrerelease() || v.compare(f.current) <= 0 {
		return nil, nil
	}
	installer, ok := findAsset(gh.Assets, InstallerName(version))
	if !ok {
		return nil, fmt.Errorf("release %s has no %s", version, InstallerName(version))
	}
	sums, ok := findAsset(gh.Assets, ChecksumsAssetName)
	if !ok {
		return nil, fmt.Errorf("release %s has no %s", version, ChecksumsAssetName)
	}
	body, status, err := f.get(ctx, sums.BrowserDownloadURL, "application/octet-stream", maxChecksumsFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ChecksumsAssetName, err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("read %s: HTTP %d", ChecksumsAssetName, status)
	}
	digest, err := ChecksumFor(body, installer.Name)
	if err != nil {
		return nil, err
	}
	return &release{
		Version:       version,
		InstallerName: installer.Name,
		InstallerURL:  installer.BrowserDownloadURL,
		InstallerSize: installer.Size,
		SHA256:        digest,
	}, nil
}

func findAsset(assets []ghAsset, name string) (ghAsset, bool) {
	for _, a := range assets {
		if a.Name == name && a.BrowserDownloadURL != "" {
			return a, true
		}
	}
	return ghAsset{}, false
}

func (f *feed) get(ctx context.Context, target, accept string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if int64(len(body)) > limit {
		return nil, resp.StatusCode, fmt.Errorf("response is larger than %d bytes", limit)
	}
	return body, resp.StatusCode, nil
}

var errNoChecksum = errors.New("no checksum entry")

// ChecksumFor finds name's SHA-256 in a sha256sum-style file: lines of "<hex>  <filename>", where a
// "*" before the name marks binary mode.
func ChecksumFor(file []byte, name string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(file))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		digest, file := strings.ToLower(fields[0]), strings.TrimPrefix(fields[1], "*")
		if file != name {
			continue
		}
		if raw, err := hex.DecodeString(digest); err != nil || len(raw) != 32 {
			return "", fmt.Errorf("%s has a malformed SHA-256 for %s", ChecksumsAssetName, name)
		}
		return digest, nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read %s: %w", ChecksumsAssetName, err)
	}
	return "", fmt.Errorf("%s has %w for %s", ChecksumsAssetName, errNoChecksum, name)
}
