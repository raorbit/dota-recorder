package setup

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDotaIsFoundInTheSteamRootItself(t *testing.T) {
	steam := t.TempDir()
	dota := makeDotaLibrary(t, steam, "dota 2 beta")

	got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam)
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

func TestDotaIsFoundInASecondLibraryFromLibraryfoldersVdf(t *testing.T) {
	steam, other := t.TempDir(), t.TempDir()
	mkdir(t, filepath.Join(steam, "steamapps"))
	dota := makeDotaLibrary(t, other, "dota 2 beta")
	writeFile(t, filepath.Join(steam, "steamapps", "libraryfolders.vdf"),
		"\"libraryfolders\"\n{\n\t\"0\"\n\t{\n\t\t\"path\"\t\""+strings.ReplaceAll(other, `\`, `\\`)+"\"\n\t}\n}\n")

	got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam)
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

func TestARenamedInstallDirIsResolvedFromTheManifest(t *testing.T) {
	steam := t.TempDir()
	dota := makeDotaLibrary(t, steam, "dota 2 test")

	got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam)
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

// A manifest whose install has no game\dota\cfg tree is left behind by a deleted install.
func TestAManifestWithoutTheCfgTreeIsNotAccepted(t *testing.T) {
	steam := t.TempDir()
	steamapps := filepath.Join(steam, "steamapps")
	mkdir(t, filepath.Join(steamapps, "common", "dota 2 beta"))
	writeFile(t, filepath.Join(steamapps, "appmanifest_570.acf"), "\"AppState\"\n{\n\t\"installdir\"\t\"dota 2 beta\"\n}\n")

	if got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam); ok {
		t.Fatalf("accepted %q", got)
	}
}

func TestAMalformedLibraryfoldersVdfStillFindsDotaInTheRoot(t *testing.T) {
	steam := t.TempDir()
	dota := makeDotaLibrary(t, steam, "dota 2 beta")
	writeFile(t, filepath.Join(steam, "steamapps", "libraryfolders.vdf"), "not valid vdf {{{")

	got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam)
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

func TestNoManifestAnywhereFindsNothing(t *testing.T) {
	steam := t.TempDir()
	mkdir(t, filepath.Join(steam, "steamapps"))

	if got, ok := newInstaller(t, noSteam(), "").findDotaUnderSteamRoot(steam); ok {
		t.Fatalf("found %q", got)
	}
}

func TestLibraryPathsAreUnescapedInOrder(t *testing.T) {
	vdf := "\"libraryfolders\"\n{\n" +
		"\t\"0\"\n\t{\n\t\t\"path\"\t\"C:\\\\Program Files (x86)\\\\Steam\"\n\t}\n" +
		"\t\"1\"\n\t{\n\t\t\"path\"\t\"D:\\\\SteamLibrary\"\n\t}\n}\n"

	got := parseLibraryPaths(vdf)
	want := []string{`C:\Program Files (x86)\Steam`, `D:\SteamLibrary`}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTheInstallDirIsParsedFromTheManifest(t *testing.T) {
	got, ok := parseInstallDir("\"AppState\"\n{\n\t\"installdir\"\t\"dota 2 beta\"\n}\n")
	if !ok || got != "dota 2 beta" {
		t.Fatalf("got %q %v", got, ok)
	}
}

func TestNothingIsFoundWhenTheRegistryAndProgramFilesHaveNoSteam(t *testing.T) {
	installer := newInstaller(t, noSteam(), filepath.Join(t.TempDir(), "absent"))

	if got, ok := installer.FindDotaInstallDir(); ok {
		t.Fatalf("found %q", got)
	}
	if result := installer.Discover(); result.Found || result.DotaDir != nil {
		t.Fatalf("discover = %+v", result)
	}
}

func TestDotaIsFoundThroughTheRegistrySteamPath(t *testing.T) {
	steam := t.TempDir()
	dota := makeDotaLibrary(t, steam, "dota 2 beta")
	// Steam writes SteamPath with forward slashes.
	installer := newInstaller(t, steamAt(filepath.ToSlash(steam)), "")

	got, ok := installer.FindDotaInstallDir()
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
	if result := installer.Discover(); !result.Found || *result.DotaDir != dota {
		t.Fatalf("discover = %+v", result)
	}
}

// 0.1.x had to force reg.exe into UTF-8 for this; the registry API returns UTF-16 decoded already.
func TestANonASCIISteamPathIsFound(t *testing.T) {
	steam := filepath.Join(t.TempDir(), "Игры", "Steam")
	dota := makeDotaLibrary(t, steam, "dota 2 beta")

	got, ok := newInstaller(t, steamAt(steam), "").FindDotaInstallDir()
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

func TestSteamRootsAreTriedFromHKCUThenHKLMThenProgramFiles(t *testing.T) {
	user, machine, programFiles := t.TempDir(), t.TempDir(), t.TempDir()
	mkdir(t, filepath.Join(programFiles, "Steam"))
	reg := &fakeRegistry{values: map[string]string{hkcuSteamPath: user, hklmInstallPath: machine}}

	got := newInstaller(t, reg, programFiles).steamRoots()
	want := []string{user, machine, filepath.Join(programFiles, "Steam")}
	if !slices.Equal(got, want) {
		t.Fatalf("roots %q, want %q", got, want)
	}
	if want := []string{hkcuSteamPath, hklmInstallPath}; !slices.Equal(reg.asked, want) {
		t.Fatalf("asked %q, want %q", reg.asked, want)
	}
}

func TestTheSameSteamRootIsOnlyTriedOnce(t *testing.T) {
	programFiles := t.TempDir()
	steam := filepath.Join(programFiles, "Steam")
	mkdir(t, steam)
	reg := &fakeRegistry{values: map[string]string{
		hkcuSteamPath:   strings.ToLower(filepath.ToSlash(steam)),
		hklmInstallPath: steam,
	}}

	if got := newInstaller(t, reg, programFiles).steamRoots(); len(got) != 1 {
		t.Fatalf("roots %q, want one", got)
	}
}

func TestARegistryFailureFallsBackToProgramFiles(t *testing.T) {
	programFiles := t.TempDir()
	dota := makeDotaLibrary(t, filepath.Join(programFiles, "Steam"), "dota 2 beta")
	reg := &fakeRegistry{errs: map[string]error{
		hkcuSteamPath:   errors.New("access denied"),
		hklmInstallPath: errors.New("access denied"),
	}}

	got, ok := newInstaller(t, reg, programFiles).FindDotaInstallDir()
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}

func TestARegistryPathThatNoLongerExistsIsSkipped(t *testing.T) {
	programFiles := t.TempDir()
	dota := makeDotaLibrary(t, filepath.Join(programFiles, "Steam"), "dota 2 beta")

	got, ok := newInstaller(t, steamAt(filepath.Join(t.TempDir(), "gone")), programFiles).FindDotaInstallDir()
	if !ok || got != dota {
		t.Fatalf("found %q %v, want %q", got, ok, dota)
	}
}
