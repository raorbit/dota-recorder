package setup

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// dotaAppID is Dota 2's Steam app id.
const dotaAppID = "570"

var (
	vdfPath       = regexp.MustCompile(`"path"\s+"([^"]+)"`)
	acfInstallDir = regexp.MustCompile(`"installdir"\s+"([^"]+)"`)
)

// registryValue is one place Steam records where it is installed.
type registryValue struct {
	root     registry.Key
	rootName string
	path     string
	name     string
}

// steamRegistryValues are tried in order: the per-user SteamPath Steam keeps current, then the
// machine-wide InstallPath the installer wrote.
func steamRegistryValues() []registryValue {
	return []registryValue{
		{registry.CURRENT_USER, "HKCU", `Software\Valve\Steam`, "SteamPath"},
		{registry.LOCAL_MACHINE, "HKLM", `SOFTWARE\WOW6432Node\Valve\Steam`, "InstallPath"},
	}
}

// FindDotaInstallDir returns the Dota 2 install folder, such as ...\steamapps\common\dota 2 beta, or
// false when no Steam root holds a Dota install with a game\dota\cfg tree.
func (i *Installer) FindDotaInstallDir() (string, bool) {
	for _, root := range i.steamRoots() {
		if dota, ok := i.findDotaUnderSteamRoot(root); ok {
			i.log.Info("setup: discovered the Dota 2 install", "dir", dota)
			return dota, true
		}
	}
	i.log.Info("setup: no Dota 2 install discovered through the Steam registry and libraryfolders.vdf")
	return "", false
}

// steamRoots returns the candidate Steam folders in priority order, without duplicates and only those
// that exist.
func (i *Installer) steamRoots() []string {
	var candidates []string
	if i.registry != nil {
		for _, value := range steamRegistryValues() {
			if path, ok := i.readRegistryPath(value); ok {
				candidates = appendUnique(candidates, path)
			}
		}
	}
	if strings.TrimSpace(i.programFilesX86) != "" {
		candidates = appendUnique(candidates, filepath.Join(i.programFilesX86, "Steam"))
	}
	var existing []string
	for _, candidate := range candidates {
		if isDir(candidate) {
			existing = append(existing, candidate)
		}
	}
	return existing
}

// readRegistryPath degrades to false on any failure, so discovery falls back to the default folder
// or the manual install instead of failing the setup request.
func (i *Installer) readRegistryPath(value registryValue) (string, bool) {
	raw, err := i.registry.StringValue(value.root, value.path, value.name)
	if err != nil {
		if !errors.Is(err, registry.ErrNotExist) {
			i.log.Debug("setup: registry read failed", "key", value.rootName+`\`+value.path, "value", value.name, "err", err)
		}
		return "", false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	// SteamPath is written with forward slashes.
	return filepath.Clean(raw), true
}

// findDotaUnderSteamRoot checks each library of one Steam root, the root itself first and then every
// path in its libraryfolders.vdf, for Dota's app manifest, and accepts the first install whose
// game\dota\cfg folder exists. A manifest left behind by a deleted install is rejected that way.
func (i *Installer) findDotaUnderSteamRoot(steamRoot string) (string, bool) {
	for _, library := range i.libraryRoots(steamRoot) {
		steamapps := filepath.Join(library, "steamapps")
		manifest := filepath.Join(steamapps, "appmanifest_"+dotaAppID+".acf")
		if !isFile(manifest) {
			continue
		}
		content, err := os.ReadFile(manifest)
		if err != nil {
			i.log.Debug("setup: could not read the Dota manifest", "path", manifest, "err", err)
			continue
		}
		installDir, ok := parseInstallDir(string(content))
		if !ok {
			continue
		}
		dota := filepath.Join(steamapps, "common", installDir)
		if isDir(filepath.Join(dota, "game", "dota", "cfg")) {
			return dota, true
		}
	}
	return "", false
}

// libraryRoots returns the Steam root followed by every library its libraryfolders.vdf declares.
func (i *Installer) libraryRoots(steamRoot string) []string {
	roots := []string{steamRoot}
	vdf := filepath.Join(steamRoot, "steamapps", "libraryfolders.vdf")
	if !isFile(vdf) {
		return roots
	}
	content, err := os.ReadFile(vdf)
	if err != nil {
		i.log.Debug("setup: could not read libraryfolders.vdf", "path", vdf, "err", err)
		return roots
	}
	for _, path := range parseLibraryPaths(string(content)) {
		roots = appendUnique(roots, path)
	}
	return roots
}

// parseLibraryPaths extracts the "path" values of a libraryfolders.vdf in order, undoing the doubled
// backslashes Valve writes. Scanning for path entries copes with both the legacy and the nested shape.
func parseLibraryPaths(vdf string) []string {
	var paths []string
	for _, match := range vdfPath.FindAllStringSubmatch(vdf, -1) {
		paths = append(paths, filepath.Clean(unescape(match[1])))
	}
	return paths
}

// parseInstallDir extracts the "installdir" value of an appmanifest_*.acf.
func parseInstallDir(acf string) (string, bool) {
	match := acfInstallDir.FindStringSubmatch(acf)
	if match == nil {
		return "", false
	}
	return unescape(match[1]), true
}

func unescape(value string) string {
	return strings.ReplaceAll(value, `\\`, `\`)
}

// appendUnique compares case-insensitively, as Windows paths are.
func appendUnique(paths []string, path string) []string {
	for _, existing := range paths {
		if strings.EqualFold(existing, path) {
			return paths
		}
	}
	return append(paths, path)
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
