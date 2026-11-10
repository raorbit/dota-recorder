package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// fakeGitHub serves one repo's latest release and its assets, the way api.github.com and its download
// host do.
type fakeGitHub struct {
	srv *httptest.Server

	mu         sync.Mutex
	tag        string
	draft      bool
	prerelease bool
	noReleases bool
	// assets maps an asset name to its bytes. A missing name is absent from the release.
	assets      map[string][]byte
	assetHits   map[string]int
	feedHeaders http.Header
}

func newFakeGitHub(t *testing.T, tag string, installer []byte) *fakeGitHub {
	t.Helper()
	g := &fakeGitHub{tag: tag, assets: map[string][]byte{}, assetHits: map[string]int{}}
	version := strings.TrimPrefix(tag, "v")
	g.assets[InstallerName(version)] = installer
	sum := sha256.Sum256(installer)
	g.assets[ChecksumsAssetName] = []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), InstallerName(version)))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.feedHeaders = r.Header.Clone()
		if g.noReleases || r.PathValue("owner") != testOwner || r.PathValue("repo") != testRepo {
			http.NotFound(w, r)
			return
		}
		var assets []ghAsset
		for name, body := range g.assets {
			assets = append(assets, ghAsset{Name: name, BrowserDownloadURL: g.srv.URL + "/download/" + name, Size: int64(len(body))})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": g.tag, "draft": g.draft, "prerelease": g.prerelease, "assets": assets,
			"html_url": "https://example.invalid/should-not-be-used",
		})
	})
	mux.HandleFunc("GET /download/{name}", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		body, ok := g.assets[r.PathValue("name")]
		g.assetHits[r.PathValue("name")]++
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	})
	g.srv = httptest.NewServer(mux)
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGitHub) hits(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.assetHits[name]
}

func (g *fakeGitHub) feed(t *testing.T, current string) *feed {
	t.Helper()
	v, err := parseSemver(current)
	if err != nil {
		t.Fatal(err)
	}
	return &feed{client: g.srv.Client(), baseURL: g.srv.URL, owner: testOwner, repo: testRepo, current: v}
}

func TestTheFeedOffersANewerReleaseWithItsChecksum(t *testing.T) {
	installer := []byte("pretend installer bytes")
	g := newFakeGitHub(t, "v1.3.0", installer)

	rel, err := g.feed(t, "1.2.0").latest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(installer)
	want := release{
		Version:       "1.3.0",
		InstallerName: "Dota-2-Recorder-Go-Setup-1.3.0.exe",
		InstallerURL:  g.srv.URL + "/download/Dota-2-Recorder-Go-Setup-1.3.0.exe",
		InstallerSize: int64(len(installer)),
		SHA256:        hex.EncodeToString(sum[:]),
	}
	if rel == nil || *rel != want {
		t.Fatalf("offer = %+v, want %+v", rel, want)
	}
	if ua := g.feedHeaders.Get("User-Agent"); ua != userAgent {
		t.Fatalf("User-Agent = %q", ua)
	}
	if accept := g.feedHeaders.Get("Accept"); accept != "application/vnd.github+json" {
		t.Fatalf("Accept = %q", accept)
	}
}

func TestTheFeedOffersNothingThatIsNotNewer(t *testing.T) {
	g := newFakeGitHub(t, "v1.2.0", []byte("x"))
	for _, current := range []string{"1.2.0", "1.3.0", "2.0.0"} {
		rel, err := g.feed(t, current).latest(context.Background())
		if err != nil || rel != nil {
			t.Errorf("running %s: offer = %+v, err = %v; want nothing", current, rel, err)
		}
	}
	// A pre-release of the same version is older than the release.
	if rel, err := g.feed(t, "1.2.0-debug").latest(context.Background()); err != nil || rel == nil {
		t.Errorf("running 1.2.0-debug: offer = %+v, err = %v; want 1.2.0", rel, err)
	}
}

func TestADraftOrPrereleaseIsNeverOffered(t *testing.T) {
	g := newFakeGitHub(t, "v2.0.0", []byte("x"))
	f := g.feed(t, "1.0.0")

	g.mu.Lock()
	g.draft = true
	g.mu.Unlock()
	if rel, err := f.latest(context.Background()); err != nil || rel != nil {
		t.Errorf("draft: offer = %+v, err = %v", rel, err)
	}

	g.mu.Lock()
	g.draft, g.prerelease = false, true
	g.mu.Unlock()
	if rel, err := f.latest(context.Background()); err != nil || rel != nil {
		t.Errorf("pre-release flag: offer = %+v, err = %v", rel, err)
	}

	beta := newFakeGitHub(t, "v2.0.0-beta.1", []byte("x"))
	if rel, err := beta.feed(t, "1.0.0").latest(context.Background()); err != nil || rel != nil {
		t.Errorf("pre-release tag: offer = %+v, err = %v", rel, err)
	}
}

func TestARepoWithNoReleasesHasNothingToOffer(t *testing.T) {
	g := newFakeGitHub(t, "v2.0.0", []byte("x"))
	g.noReleases = true
	if rel, err := g.feed(t, "1.0.0").latest(context.Background()); err != nil || rel != nil {
		t.Fatalf("offer = %+v, err = %v", rel, err)
	}
}

func TestAReleaseMissingItsInstallerOrChecksumsIsAnError(t *testing.T) {
	for _, missing := range []string{InstallerName("2.0.0"), ChecksumsAssetName} {
		g := newFakeGitHub(t, "v2.0.0", []byte("x"))
		delete(g.assets, missing)
		rel, err := g.feed(t, "1.0.0").latest(context.Background())
		if err == nil || !strings.Contains(err.Error(), missing) {
			t.Errorf("without %s: offer = %+v, err = %v", missing, rel, err)
		}
	}
}

func TestAReleaseWhoseChecksumsLackTheInstallerIsAnError(t *testing.T) {
	g := newFakeGitHub(t, "v2.0.0", []byte("x"))
	g.assets[ChecksumsAssetName] = []byte(strings.Repeat("0", 64) + "  something-else.exe\n")
	if _, err := g.feed(t, "1.0.0").latest(context.Background()); !errors.Is(err, errNoChecksum) {
		t.Fatalf("err = %v, want a missing-entry error", err)
	}
}

func TestAnUnreadableFeedIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/broken/releases/latest") {
			_, _ = w.Write([]byte("{not json"))
			return
		}
		http.Error(w, "rate limited", http.StatusForbidden)
	}))
	defer srv.Close()
	for _, repo := range []string{"broken", "limited"} {
		f := &feed{client: srv.Client(), baseURL: srv.URL, owner: "o", repo: repo, current: semver{major: 1}}
		if _, err := f.latest(context.Background()); err == nil {
			t.Errorf("%s: no error", repo)
		}
	}
}

func TestChecksumsMatchTheInstallerLine(t *testing.T) {
	digest := strings.Repeat("ab", 32)
	file := []byte("# sha256\r\n" +
		strings.Repeat("cd", 32) + "  Dota-2-Recorder-Go-Setup-1.2.0.exe\r\n" +
		"\r\n" +
		strings.ToUpper(digest) + " *Dota-2-Recorder-Go-Setup-1.3.0.exe\r\n")
	got, err := ChecksumFor(file, "Dota-2-Recorder-Go-Setup-1.3.0.exe")
	if err != nil || got != digest {
		t.Fatalf("checksum = %q, err = %v; want %q", got, err, digest)
	}
}

func TestAMissingChecksumEntryIsAnError(t *testing.T) {
	_, err := ChecksumFor([]byte(strings.Repeat("ab", 32)+"  other.exe\n"), "Dota-2-Recorder-Go-Setup-1.3.0.exe")
	if !errors.Is(err, errNoChecksum) {
		t.Fatalf("err = %v", err)
	}
	if _, err := ChecksumFor(nil, "x.exe"); !errors.Is(err, errNoChecksum) {
		t.Fatalf("empty file: err = %v", err)
	}
}

func TestAMalformedChecksumIsAnError(t *testing.T) {
	for _, digest := range []string{"abc", strings.Repeat("zz", 32), strings.Repeat("ab", 31)} {
		if _, err := ChecksumFor([]byte(digest+"  x.exe\n"), "x.exe"); err == nil || errors.Is(err, errNoChecksum) {
			t.Errorf("digest %q: err = %v, want a malformed-digest error", digest, err)
		}
	}
}

func TestReleaseNotesPointAtThisReposReleasePages(t *testing.T) {
	base := "https://github.com/raorbit/dota-recorder-go/releases"
	cases := map[string]string{
		"":                 base,
		"1.2.3":            base + "/tag/v1.2.3",
		"v1.2.3":           base + "/tag/v1.2.3",
		"1.2.3-beta.1":     base + "/tag/v1.2.3-beta.1",
		"../../../evil":    base,
		"1.2.3/../../x":    base,
		"https://evil.com": base,
	}
	for version, want := range cases {
		if got := ReleaseNotesURL(testOwner, testRepo, version); got != want {
			t.Errorf("ReleaseNotesURL(%q) = %q, want %q", version, got, want)
		}
	}
}

// The installer's file name is defined by OutFile in the NSIS script; the updater has to ask the
// release for exactly that asset.
func TestTheInstallerNameMatchesTheNSISOutFile(t *testing.T) {
	script, err := os.ReadFile("../../build/windows/installer.nsi")
	if err != nil {
		t.Skipf("installer.nsi not readable: %v", err)
	}
	m := regexp.MustCompile(`(?m)^OutFile\s+"[^"]*\\([^"\\]+)"`).FindSubmatch(script)
	if m == nil {
		t.Fatal("no OutFile line in installer.nsi")
	}
	if got, want := strings.ReplaceAll(string(m[1]), "${VERSION}", "1.2.3"), InstallerName("1.2.3"); got != want {
		t.Fatalf("installer.nsi builds %q, the updater asks for %q", got, want)
	}
}
