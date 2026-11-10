package setup

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"golang.org/x/sys/windows/registry"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const testPort = 3323

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeRegistry stands in for the Windows registry, which tests must never read. Values it doesn't
// hold are missing, as on a machine without Steam.
type fakeRegistry struct {
	values map[string]string
	errs   map[string]error

	mu    sync.Mutex
	asked []string
}

func registryName(root registry.Key, path, name string) string {
	prefix := "?"
	switch root {
	case registry.CURRENT_USER:
		prefix = "HKCU"
	case registry.LOCAL_MACHINE:
		prefix = "HKLM"
	}
	return prefix + `\` + path + ` ` + name
}

func (f *fakeRegistry) StringValue(root registry.Key, path, name string) (string, error) {
	key := registryName(root, path, name)
	f.mu.Lock()
	f.asked = append(f.asked, key)
	f.mu.Unlock()
	if err, ok := f.errs[key]; ok {
		return "", err
	}
	if value, ok := f.values[key]; ok {
		return value, nil
	}
	return "", registry.ErrNotExist
}

const (
	hkcuSteamPath   = `HKCU\Software\Valve\Steam SteamPath`
	hklmInstallPath = `HKLM\SOFTWARE\WOW6432Node\Valve\Steam InstallPath`
)

// steamAt is a registry whose SteamPath names root.
func steamAt(root string) *fakeRegistry {
	return &fakeRegistry{values: map[string]string{hkcuSteamPath: root}}
}

func noSteam() *fakeRegistry {
	return &fakeRegistry{}
}

func newSettings(t *testing.T) *settings.Store {
	t.Helper()
	dir := t.TempDir()
	store, err := settings.Load(filepath.Join(dir, "data"), filepath.Join(dir, "video"), quietLog())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newInstaller(t *testing.T, reg Registry, programFilesX86 string) *Installer {
	t.Helper()
	return New(Options{
		Settings:        newSettings(t),
		GSIPort:         testPort,
		Registry:        reg,
		ProgramFilesX86: programFilesX86,
		Logger:          quietLog(),
	})
}

// makeDotaLibrary writes a Dota install, its manifest and its game\dota\cfg tree, under library.
func makeDotaLibrary(t *testing.T, library, installDir string) string {
	t.Helper()
	steamapps := filepath.Join(library, "steamapps")
	writeFile(t, filepath.Join(steamapps, "appmanifest_570.acf"),
		"\"AppState\"\n{\n\t\"appid\"\t\"570\"\n\t\"installdir\"\t\""+installDir+"\"\n}\n")
	dota := filepath.Join(steamapps, "common", installDir)
	mkdir(t, filepath.Join(dota, "game", "dota", "cfg"))
	return dota
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}
