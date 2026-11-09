// Command fetch-hero-icons downloads the Dota 2 hero portraits into
// frontend/src/data/hero-portraits, so icons render offline. Vite bundles them; a hero missing from
// the set (released after the last build, say) falls back to Valve's CDN at render time.
//
// Unlike OBS and ffmpeg these have a runtime fallback, so the rules are looser:
//
//   - A failed hero list never blocks the build: warn and carry on.
//   - A systemic download failure (more than maxToleratedFailures) does abort, so a gutted bundle
//     can't ship unnoticed.
//   - The .ok marker is written only after a complete download and is only trusted if the PNGs are
//     still on disk, so a partial run heals itself on the next build.
//   - Bumping HERO_ICONS_VERSION re-pulls every portrait, overwriting in place, so a failed list
//     fetch leaves the old bundle intact.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

const (
	defaultVersion  = "2026-07-14"
	defaultHeroList = "https://api.opendota.com/api/heroStats"
	defaultCDNBase  = "https://cdn.cloudflare.steamstatic.com/apps/dota2/images/dota_react/heroes/"

	// OpenDota and the Steam CDN sit behind Cloudflare, which refuses bare programmatic clients.
	userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) " +
		"Chrome/130.0.0.0 Safari/537.36"

	maxToleratedFailures = 5
	concurrency          = 8
	heroPrefix           = "npc_dota_hero_"
)

var (
	browserHeaders = map[string]string{"User-Agent": userAgent}
	markerCount    = regexp.MustCompile(`(\d+)\s+portraits`)
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	root, err := fetch.RepoRoot()
	if err != nil {
		return err
	}
	version := fetch.Env("HERO_ICONS_VERSION", defaultVersion)
	listURL := fetch.Env("HERO_LIST_URL", defaultHeroList)
	cdnBase := fetch.Env("HERO_CDN_BASE", defaultCDNBase)

	outDir := filepath.Join(root, "frontend", "src", "data", "hero-portraits")
	markerName := ".hero-icons-" + version + ".ok"
	marker := filepath.Join(outDir, markerName)

	// A bare marker with the PNGs deleted must not count as done.
	if fetch.Exists(marker) {
		have, want := len(glob(outDir, "*.png")), recordedPortraits(marker)
		if have > 0 && have >= want {
			fmt.Printf("Hero portraits %s already bundled (%d on disk), skipping.\n", version, have)
			return nil
		}
		fmt.Printf("[!] marker present but only %d/%d portraits on disk, re-fetching.\n", have, want)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}

	staleMarkers := slices.DeleteFunc(glob(outDir, ".hero-icons-*.ok"), func(path string) bool {
		return filepath.Base(path) == markerName
	})
	refresh := len(staleMarkers) > 0
	if refresh {
		fmt.Printf("HERO_ICONS_VERSION is now %s, refreshing every portrait.\n", version)
	}

	fmt.Println("Fetching hero list from", listURL)
	slugs, err := heroSlugs(listURL)
	if err != nil {
		fmt.Printf("[!] %v\n[!] Skipping the hero-icon bundle; the app will use the CDN fallback at runtime.\n", err)
		return nil
	}

	fmt.Printf("Downloading %d hero portraits (concurrency %d)...\n", len(slugs), concurrency)
	failures := downloadAll(slugs, outDir, cdnBase, refresh)
	got := len(slugs) - len(failures)
	if len(failures) > maxToleratedFailures {
		return fmt.Errorf("only %d/%d portraits downloaded (%d failed): %s\n"+
			"this looks systemic (bad CDN path or network), so aborting rather than shipping a gutted bundle",
			got, len(slugs), len(failures), strings.Join(failures, ", "))
	}
	if len(failures) > 0 {
		// Withholding the marker makes the next build retry just these.
		fmt.Printf("[!] Bundled %d/%d; %d will be retried next build (CDN fallback meanwhile): %s\n",
			got, len(slugs), len(failures), strings.Join(failures, ", "))
		return nil
	}
	for _, stale := range staleMarkers {
		if err := os.Remove(stale); err != nil {
			return err
		}
	}
	if err := os.WriteFile(marker, fmt.Appendf(nil, "%s\n%d portraits\n", version, got), 0o644); err != nil {
		return err
	}
	fmt.Printf("Bundled all %d hero portraits in %s\n", got, outDir)
	return nil
}

func glob(dir, pattern string) []string {
	matches, err := filepath.Glob(filepath.Join(dir, pattern))
	if err != nil {
		panic(err) // the patterns are constants
	}
	return matches
}

func recordedPortraits(marker string) int {
	raw, err := os.ReadFile(marker)
	if err != nil {
		return 0
	}
	match := markerCount.FindSubmatch(raw)
	if match == nil {
		return 0
	}
	count, err := strconv.Atoi(string(match[1]))
	if err != nil {
		return 0
	}
	return count
}

// heroSlugs fetches OpenDota's hero list and derives each hero's portrait file name.
func heroSlugs(url string) ([]string, error) {
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("hero list fetch failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hero list fetch failed: %s for %s", response.Status, url)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("hero list fetch failed: %w", err)
	}
	return parseHeroSlugs(body)
}

// parseHeroSlugs turns the heroStats body into unique slugs: the hero's name minus its prefix, which
// is also the CDN file name and the slug frontend/src/data/heroes.ts derives.
func parseHeroSlugs(body []byte) ([]string, error) {
	var heroes []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(body, &heroes); err != nil {
		return nil, fmt.Errorf("hero list was not the expected JSON: %w", err)
	}
	var slugs []string
	for _, hero := range heroes {
		slug := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(hero.Name, heroPrefix)))
		if slug != "" && !slices.Contains(slugs, slug) {
			slugs = append(slugs, slug)
		}
	}
	if len(slugs) == 0 {
		return nil, fmt.Errorf("no hero slugs derived; the OpenDota response shape may have changed")
	}
	return slugs, nil
}

// downloadAll fetches the portraits with bounded concurrency and returns the slugs that failed.
func downloadAll(slugs []string, outDir, cdnBase string, refresh bool) []string {
	queue := make(chan string)
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		failures []string
	)
	for range concurrency {
		wg.Go(func() {
			for slug := range queue {
				if err := downloadPortrait(slug, outDir, cdnBase, refresh); err != nil {
					fmt.Printf("[!] %s: %v, skipping (CDN fallback at runtime)\n", slug, err)
					mu.Lock()
					failures = append(failures, slug)
					mu.Unlock()
				}
			}
		})
	}
	for _, slug := range slugs {
		queue <- slug
	}
	close(queue)
	wg.Wait()
	return failures
}

// downloadPortrait saves one portrait. A file already on disk is skipped, which resumes a partial
// run, unless this is a refresh, where the download overwrites it.
func downloadPortrait(slug, outDir, cdnBase string, force bool) error {
	dest := filepath.Join(outDir, slug+".png")
	if info, err := os.Stat(dest); !force && err == nil && info.Size() > 0 {
		return nil
	}
	if err := fetch.Download(cdnBase+slug+".png", dest, browserHeaders); err != nil {
		return err
	}
	info, err := os.Stat(dest)
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		os.Remove(dest)
		return fmt.Errorf("empty download")
	}
	return nil
}
