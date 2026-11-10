package appinfo

import (
	"os"
	"path/filepath"
	"testing"
)

// A development or debug build sits in a source tree. Updating it, or pointing a sign-in entry at it,
// would act on a build folder.
func TestOnlyAReleaseVersionCountsAsInstalled(t *testing.T) {
	cases := map[string]bool{
		"0.2.0":       true,
		"1.0.0":       true,
		"dev":         false,
		"0.2.0-dev":   false,
		"0.2.0-debug": false,
	}
	for version, want := range cases {
		if got := isInstalledVersion(version); got != want {
			t.Errorf("isInstalledVersion(%q) = %v, want %v", version, got, want)
		}
	}
}

// `task build` stamps a release version on an exe that then sits in bin/. Run from there it must not
// update itself or take over the sign-in entry of the copy that is really installed.
func TestOnlyACopyBesideTheInstallersUninstallerCountsAsInstalled(t *testing.T) {
	buildFolder := t.TempDir()
	installFolder := t.TempDir()
	if err := os.WriteFile(filepath.Join(installFolder, uninstallerName), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	folderNamedLikeIt := t.TempDir()
	if err := os.Mkdir(filepath.Join(folderNamedLikeIt, uninstallerName), 0o755); err != nil {
		t.Fatal(err)
	}

	if !isInstalled("0.2.0", installFolder) {
		t.Error("a release build beside its uninstaller was not counted as installed")
	}
	if isInstalled("0.2.0", buildFolder) {
		t.Error("a release build in a build folder was counted as installed")
	}
	if isInstalled("0.2.0-debug", installFolder) || isInstalled("dev", installFolder) {
		t.Error("a development build was counted as installed because of where it sat")
	}
	if isInstalled("0.2.0", folderNamedLikeIt) {
		t.Error("a folder named like the uninstaller was taken for it")
	}
}
