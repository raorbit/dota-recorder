package setup

import (
	"encoding/json"
	"testing"
)

// These pin the JSON the frontend reads from the setup routes. Absent paths must be null, not "".

func marshal(t *testing.T, v any) string {
	t.Helper()
	content, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestAFoundDiscoveryCarriesTheDotaDir(t *testing.T) {
	dir := `C:\dota`
	got := marshal(t, DiscoverResult{Found: true, DotaDir: &dir})
	if want := `{"found":true,"dotaDir":"C:\\dota"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestADiscoveryThatFoundNothingHasANullDir(t *testing.T) {
	got := marshal(t, DiscoverResult{})
	if want := `{"found":false,"dotaDir":null}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestAnInstallResultCarriesItsPaths(t *testing.T) {
	dir, cfg := `C:\dota`, `C:\dota\cfg.cfg`
	got := marshal(t, InstallResult{Installed: true, DotaDir: &dir, CfgPath: &cfg})
	if want := `{"installed":true,"dotaDir":"C:\\dota","cfgPath":"C:\\dota\\cfg.cfg"}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestAnInstallThatFoundNoDotaHasNullPaths(t *testing.T) {
	got := marshal(t, InstallResult{})
	if want := `{"installed":false,"dotaDir":null,"cfgPath":null}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestManualInstructionsCarryTheBodyAndFileName(t *testing.T) {
	got := marshal(t, ManualInstructions{CfgFileName: CfgFileName, CfgBody: "\"dota-recorder\"\n{}\n"})
	want := `{"cfgFileName":"gamestate_integration_dotarec_go.cfg","cfgBody":"\"dota-recorder\"\n{}\n","targetDir":null}`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
