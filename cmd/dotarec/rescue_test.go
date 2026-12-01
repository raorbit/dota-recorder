package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/update"
)

// releaseFeed serves what GitHub serves for a repository whose latest release is version: the
// release, its installer and its checksums. A blank version is a repository with no release. tamper
// makes the installer served differ from the one the checksums name.
func releaseFeed(t *testing.T, version string, tamper bool) (baseURL string, installer []byte) {
	t.Helper()
	installer = []byte("the installer of " + version)
	name := update.InstallerName(version)
	digest := sha256.Sum256(installer)
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/repos/someone/recorder/releases/latest", func(w http.ResponseWriter, _ *http.Request) {
		if version == "" {
			http.NotFound(w, nil)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v" + version,
			"assets": []map[string]any{
				{"name": name, "browser_download_url": server.URL + "/installer", "size": len(installer)},
				{"name": update.ChecksumsAssetName, "browser_download_url": server.URL + "/checksums"},
			},
		})
	})
	mux.HandleFunc("/checksums", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(hex.EncodeToString(digest[:]) + "  " + name + "\n"))
	})
	mux.HandleFunc("/installer", func(w http.ResponseWriter, _ *http.Request) {
		if tamper {
			_, _ = w.Write([]byte("something else of the same name"))
			return
		}
		_, _ = w.Write(installer)
	})
	return server.URL, installer
}

// rescueOptions are the options of a rescue of version 0.2.0 against the feed at baseURL. started
// receives the installer the rescue starts.
func rescueOptions(t *testing.T, baseURL string, started *[]string) update.Options {
	t.Helper()
	return update.Options{
		CurrentVersion: "0.2.0",
		Owner:          "someone",
		Repo:           "recorder",
		FeedBaseURL:    baseURL,
		DownloadDir:    t.TempDir(),
		PrefsDir:       t.TempDir(),
		Install: func(installer string) error {
			*started = append(*started, installer)
			return nil
		},
	}
}

func runRescue(t *testing.T, opts update.Options) (installing bool, offered string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return rescue(ctx, opts, 5*time.Millisecond)
}

// A version that can't start is the one case its own updater can't mend: it never runs. The start
// that failed fetches the newer version itself and starts its installer.
func TestAStartThatFailedInstallsANewerVersion(t *testing.T) {
	baseURL, installer := releaseFeed(t, "0.2.1", false)
	var started []string

	installing, offered := runRescue(t, rescueOptions(t, baseURL, &started))

	if !installing || offered != "0.2.1" {
		t.Fatalf("installing = %v, offered = %q, want 0.2.1 being installed", installing, offered)
	}
	if len(started) != 1 {
		t.Fatalf("installers started: %q, want one", started)
	}
	got, err := os.ReadFile(started[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(installer) {
		t.Errorf("the installer started holds %q, want the release's", got)
	}
}

func TestWithNothingNewerAFailedStartInstallsNothing(t *testing.T) {
	for name, version := range map[string]string{"no release at all": "", "the version that is running": "0.2.0", "an older one": "0.1.23"} {
		t.Run(name, func(t *testing.T) {
			baseURL, _ := releaseFeed(t, version, false)
			var started []string

			installing, offered := runRescue(t, rescueOptions(t, baseURL, &started))

			if installing || offered != "" || len(started) != 0 {
				t.Errorf("installing = %v, offered = %q, started %q, want nothing", installing, offered, started)
			}
		})
	}
}

// Auto-update turned off is the user's choice, and a failed start doesn't overrule it. The version is
// handed back for the failure message to name.
func TestWithAutoUpdateOffTheNewerVersionIsOnlyOffered(t *testing.T) {
	baseURL, _ := releaseFeed(t, "0.2.1", false)
	var started []string
	opts := rescueOptions(t, baseURL, &started)
	prefs := filepath.Join(opts.PrefsDir, update.PrefsFileName)
	if err := os.WriteFile(prefs, []byte(`{"autoUpdate": false}`), 0o644); err != nil {
		t.Fatal(err)
	}

	installing, offered := runRescue(t, opts)

	if installing || offered != "0.2.1" || len(started) != 0 {
		t.Errorf("installing = %v, offered = %q, started %q, want 0.2.1 offered and nothing started", installing, offered, started)
	}
}

func TestAnInstallerThatWontStartLeavesTheVersionOffered(t *testing.T) {
	baseURL, _ := releaseFeed(t, "0.2.1", false)
	var started []string
	opts := rescueOptions(t, baseURL, &started)
	opts.Install = func(string) error { return errors.New("access is denied") }

	installing, offered := runRescue(t, opts)

	if installing || offered != "0.2.1" {
		t.Errorf("installing = %v, offered = %q, want 0.2.1 offered and not being installed", installing, offered)
	}
}

func TestADownloadThatDoesNotMatchItsChecksumIsNeverStarted(t *testing.T) {
	baseURL, _ := releaseFeed(t, "0.2.1", true)
	var started []string

	installing, _ := runRescue(t, rescueOptions(t, baseURL, &started))

	if installing || len(started) != 0 {
		t.Errorf("installing = %v, started %q, want nothing started", installing, started)
	}
}

func TestTheStartupDialogNamesANewerVersionThatWasNotInstalled(t *testing.T) {
	err := errors.New("open the database: disk I/O error")

	with := startupFailureMessage(err, testLogDir, "0.2.1")
	without := startupFailureMessage(err, testLogDir, "")

	if !strings.Contains(with, "Version 0.2.1 is available") || !strings.Contains(with, "/releases/tag/v0.2.1") {
		t.Errorf("message = %q, want the newer version and its page", with)
	}
	if strings.Contains(without, "is available") {
		t.Errorf("message = %q, want no version offered", without)
	}
}
