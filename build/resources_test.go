package build

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The version lives in two files by hand: frontend/package.json (the sidebar label and the linker
// stamp) and build/windows/info.json (the exe's file properties). This keeps them from drifting.
func TestVersionsAgree(t *testing.T) {
	var pkg struct {
		Version string `json:"version"`
	}
	readJSON(t, "../frontend/package.json", &pkg)
	if pkg.Version == "" {
		t.Fatal("frontend/package.json has no version")
	}

	var info struct {
		Fixed struct {
			FileVersion    string `json:"file_version"`
			ProductVersion string `json:"product_version"`
		} `json:"fixed"`
		Info map[string]struct {
			FileVersion    string
			ProductVersion string
		} `json:"info"`
	}
	readJSON(t, "windows/info.json", &info)

	got := []string{info.Fixed.FileVersion, info.Fixed.ProductVersion}
	for _, language := range info.Info {
		got = append(got, language.FileVersion, language.ProductVersion)
	}
	for _, version := range got {
		if version != pkg.Version {
			t.Fatalf("build/windows/info.json says %q, frontend/package.json says %q", version, pkg.Version)
		}
	}
}

func TestIconIsAnIcoFile(t *testing.T) {
	if !strings.HasPrefix(string(Icon), "\x00\x00\x01\x00") {
		t.Fatal("icon.ico does not start with the ICO header")
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}
