// Command fetch-obs downloads the pinned portable OBS, verifies its sha256 and extracts it to
// build/obs/obs-portable. The installer ships that directory; at first run the app copies it to a
// writable per-user folder and configures it, so the user installs nothing.
//
// OBS_VERSION and OBS_SHA256 override the pin. When trying a new version, a mismatch prints the
// computed hash to paste in below.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

// The README's "Bundled software" names this version and links its source, so it changes with the pin.
const (
	defaultVersion = appinfo.OBSVersion
	defaultSHA256  = "8d97e4563bd8d22d03e63042aa7dccede1d555c9bd35ce8a9e5019b0d0201bf6"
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
	version := fetch.Env("OBS_VERSION", defaultVersion)
	sum := fetch.Env("OBS_SHA256", defaultSHA256)

	outDir := filepath.Join(root, "build", "obs")
	cacheDir := filepath.Join(outDir, "cache")
	portableDir := filepath.Join(outDir, "obs-portable")
	marker := filepath.Join(outDir, ".obs-"+version+".ok")
	obs64 := filepath.Join(portableDir, "bin", "64bit", "obs64.exe")
	zipName := "OBS-Studio-" + version + "-Windows-x64.zip"
	zipPath := filepath.Join(cacheDir, zipName)
	url := "https://github.com/obsproject/obs-studio/releases/download/" + version + "/" + zipName

	if fetch.Exists(marker) && fetch.Exists(obs64) {
		fmt.Printf("OBS %s already bundled at %s, skipping.\n", version, portableDir)
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	if fetch.Exists(zipPath) {
		fmt.Println("Using cached zip", zipPath)
	} else {
		fmt.Println("Downloading", url)
		if err := fetch.Download(url, zipPath, nil); err != nil {
			return err
		}
	}
	if err := fetch.VerifySHA256(zipPath, sum); err != nil {
		return err
	}
	fmt.Println("sha256 verified. Extracting to", portableDir)

	if err := os.RemoveAll(portableDir); err != nil {
		return err
	}
	if err := fetch.Unzip(zipPath, portableDir); err != nil {
		return err
	}
	if !fetch.Exists(obs64) {
		return fmt.Errorf("extraction did not produce %s; the OBS zip layout may have changed", obs64)
	}
	if err := os.WriteFile(marker, []byte(version), 0o644); err != nil {
		return err
	}
	fmt.Printf("OBS %s bundled at %s\n", version, portableDir)
	return nil
}
