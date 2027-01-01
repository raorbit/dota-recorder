// Command fetch-ffmpeg downloads the pinned static ffmpeg build, verifies its sha256 and extracts
// only ffmpeg.exe and its LICENSE to build/ffmpeg. ffmpeg is a GPL binary, so the license has to
// ship next to it.
//
// The default is a version-tagged gyan.dev release asset, which is immutable, so the pin reproduces
// byte for byte. FFMPEG_VERSION, FFMPEG_SHA256 and FFMPEG_URL override it. When trying a new
// version, a mismatch prints the computed hash to paste in below.
package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

// The README's "Bundled software" names this version and the FFmpeg commit it was built from (the
// release's page on GitHub gives it), so both change with the pin.
const (
	defaultVersion = "8.1.2"
	defaultSHA256  = "db580001caa24ac104c8cb856cd113a87b0a443f7bdf47d8c12b1d740584a2ec"
)

var licenseName = regexp.MustCompile(`(?i)^licen[sc]e(\.txt)?$`)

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
	version := fetch.Env("FFMPEG_VERSION", defaultVersion)
	sum := fetch.Env("FFMPEG_SHA256", defaultSHA256)
	url := fetch.Env("FFMPEG_URL",
		"https://github.com/GyanD/codexffmpeg/releases/download/"+version+"/ffmpeg-"+version+"-essentials_build.zip")

	outDir := filepath.Join(root, "build", "ffmpeg")
	cacheDir := filepath.Join(outDir, "cache")
	zipPath := filepath.Join(cacheDir, "ffmpeg-"+version+".zip")
	marker := filepath.Join(root, "build", ".ffmpeg-"+version+".ok")
	ffmpegExe := filepath.Join(outDir, "ffmpeg.exe")
	licenseFile := filepath.Join(outDir, "LICENSE")

	if fetch.Exists(marker) && fetch.Exists(ffmpegExe) && fetch.Exists(licenseFile) {
		fmt.Printf("ffmpeg %s already bundled at %s, skipping.\n", version, ffmpegExe)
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
	fmt.Println("sha256 verified. Extracting to", outDir)

	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer reader.Close()
	exeEntry, licenseEntry, err := findEntries(reader.File)
	if err != nil {
		return err
	}
	if err := fetch.ExtractEntry(exeEntry, ffmpegExe); err != nil {
		return err
	}
	if err := fetch.ExtractEntry(licenseEntry, licenseFile); err != nil {
		return err
	}
	if err := os.WriteFile(marker, []byte(version), 0o644); err != nil {
		return err
	}
	fmt.Printf("ffmpeg %s bundled at %s\n", version, ffmpegExe)
	return nil
}

// findEntries locates bin/ffmpeg.exe and the LICENSE. These zips wrap everything in a versioned
// top-level directory whose exact name isn't worth hardcoding.
func findEntries(files []*zip.File) (exe, license *zip.File, err error) {
	for _, file := range files {
		if file.FileInfo().IsDir() {
			continue
		}
		dir, base := path.Split(file.Name)
		switch {
		case exe == nil && strings.EqualFold(base, "ffmpeg.exe") && strings.EqualFold(path.Base(dir), "bin"):
			exe = file
		case license == nil && licenseName.MatchString(base):
			license = file
		}
	}
	if exe == nil {
		return nil, nil, errors.New("the zip has no bin/ffmpeg.exe; its layout may have changed")
	}
	if license == nil {
		return nil, nil, errors.New("the zip has no LICENSE; its layout may have changed")
	}
	return exe, license, nil
}
