package windows_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// The build that ran beside 0.1.x left a cfg of its own in Dota's folder, pointing Dota at a port
// nothing listens on any more. The probe looks for Dota where the registry says Steam is and in
// every library Steam's libraryfolders.vdf names, as the installer does.
func TestTheInstallerRemovesTheCoexistingBuildsCfgFromDota(t *testing.T) {
	makensis := findMakensis(t)
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.exe")
	key := fmt.Sprintf(`Software\dotarec-cfg-probe-%d`, os.Getpid())
	script := filepath.Join("testdata", "coexisting-cfg-probe.nsi")
	if out, err := exec.Command(makensis, "-V2", "-DOUT="+probe, "-DSTEAM_USER_KEY="+key, script).CombinedOutput(); err != nil {
		t.Fatalf("compile the probe: %v\n%s", err, out)
	}
	deleteKey := func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, key); err != nil && !errors.Is(err, registry.ErrNotExist) {
			t.Errorf(`delete HKCU\%s: %v`, key, err)
		}
	}
	t.Cleanup(deleteKey)
	write := func(t *testing.T, path, content string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	runProbe := func(t *testing.T) {
		t.Helper()
		result := filepath.Join(dir, "result.txt")
		if err := os.Remove(result); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, probe).CombinedOutput(); err != nil {
			t.Fatalf("run the probe: %v\n%s", err, out)
		}
		if got, err := os.ReadFile(result); err != nil || string(got) != "done" {
			t.Fatalf("the probe wrote %q, %v", got, err)
		}
	}
	cfgIn := func(library, name string) string {
		return filepath.Join(library, "steamapps", "common", "dota 2 beta", "game", "dota", "cfg", "gamestate_integration", name)
	}
	const coexisting, legacy = "gamestate_integration_dotarec_go.cfg", "gamestate_integration_dotarec.cfg"
	setSteamPath := func(t *testing.T, steam string) {
		t.Helper()
		opened, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		// Steam writes it in lower case with forward slashes.
		if err := opened.SetStringValue("SteamPath", strings.ToLower(filepath.ToSlash(steam))); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("Dota in a second library", func(t *testing.T) {
		deleteKey()
		steam := filepath.Join(dir, "Program Files (x86)", "Steam")
		library := filepath.Join(dir, "Games", "Steam Library")
		unlisted := filepath.Join(dir, "Not A Library")
		escaped := func(path string) string { return strings.ReplaceAll(path, `\`, `\\`) }
		// The shape Steam writes: tabs, doubled backslashes, other keys between the paths.
		write(t, filepath.Join(steam, "steamapps", "libraryfolders.vdf"), "\"libraryfolders\"\n{\n"+
			"\t\"0\"\n\t{\n\t\t\"path\"\t\t\""+escaped(steam)+"\"\n\t\t\"label\"\t\t\"\"\n\t\t\"apps\"\n\t\t{\n\t\t\t\"228980\"\t\t\"1\"\n\t\t}\n\t}\n"+
			"\t\"1\"\n\t{\n\t\t\"path\"\t\t\""+escaped(library)+"\"\n\t\t\"label\"\t\t\"\"\n\t\t\"apps\"\n\t\t{\n\t\t\t\"570\"\t\t\"1\"\n\t\t}\n\t}\n}\n")
		gone := []string{write(t, cfgIn(steam, coexisting), "go"), write(t, cfgIn(library, coexisting), "go")}
		kept := []string{
			write(t, cfgIn(steam, legacy), "0.1.x"),
			write(t, cfgIn(library, legacy), "0.1.x"),
			write(t, cfgIn(library, coexisting+".bak"), "a copy someone kept"),
			write(t, cfgIn(library, "gamestate_integration_other_tool.cfg"), "another program's"),
			write(t, cfgIn(unlisted, coexisting), "not in a library Steam knows"),
		}
		setSteamPath(t, steam)

		runProbe(t)

		for _, path := range gone {
			if exists(path) {
				t.Errorf("%s is still there", path)
			}
		}
		for _, path := range kept {
			if !exists(path) {
				t.Errorf("%s was removed", path)
			}
		}
	})

	t.Run("a Steam folder with no library list", func(t *testing.T) {
		deleteKey()
		steam := filepath.Join(dir, "Steam Alone")
		gone := write(t, cfgIn(steam, coexisting), "go")
		kept := write(t, cfgIn(steam, legacy), "0.1.x")
		setSteamPath(t, steam)

		runProbe(t)

		if exists(gone) || !exists(kept) {
			t.Errorf("coexisting cfg there: %v, 0.1.x's cfg there: %v", exists(gone), exists(kept))
		}
	})

	t.Run("no Steam on the machine", func(t *testing.T) {
		deleteKey()
		runProbe(t)
	})
}
