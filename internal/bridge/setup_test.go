package bridge

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/setup"
)

// setupDotaTree lays out a Steam folder with Dota installed under the fixture's fake Program Files,
// and returns Dota's gamestate_integration folder.
func setupDotaTree(t *testing.T, f *fixture) string {
	t.Helper()
	steamapps := filepath.Join(f.programFiles, "Steam", "steamapps")
	integration := filepath.Join(steamapps, "common", "dota 2 beta", "game", "dota", "cfg", "gamestate_integration")
	if err := os.MkdirAll(integration, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(steamapps, "appmanifest_570.acf"), []byte("\"AppState\"\n{\n\t\"appid\"\t\t\"570\"\n\t\"installdir\"\t\t\"dota 2 beta\"\n}\n"))
	return integration
}

func TestInstallingGSIWritesTheCfgIntoDotaAndSaysWhere(t *testing.T) {
	f := newFixture(t)
	integration := setupDotaTree(t, f)

	rec := f.do(http.MethodPost, "/setup/gsi/install", nil)

	wantStatus(t, rec, http.StatusOK)
	result := decode[setup.InstallResult](t, rec)
	cfg := filepath.Join(integration, setup.CfgFileName)
	if !result.Installed || result.CfgPath == nil || *result.CfgPath != cfg || result.DotaDir == nil {
		t.Fatalf("result = %+v, want the cfg at %s", result, cfg)
	}
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token := f.config.Get().GSIAuthToken
	if token == "" || !strings.Contains(string(body), token) || !strings.Contains(string(body), "http://127.0.0.1:3223/gsi") {
		t.Fatalf("cfg = %s, want this app's port and the saved token %q", body, token)
	}
}

// Dota not being found is an answer the page acts on, with nulls it can test for.
func TestInstallingGSIWithoutDotaAnswersNotInstalled(t *testing.T) {
	f := newFixture(t)

	rec := f.do(http.MethodPost, "/setup/gsi/install", nil)

	wantStatus(t, rec, http.StatusOK)
	if body := strings.TrimSpace(rec.Body.String()); body != `{"installed":false,"dotaDir":null,"cfgPath":null}` {
		t.Fatalf("body = %s", body)
	}
}

func TestTheManualInstructionsCarryTheSameCfgTheInstallWrites(t *testing.T) {
	f := newFixture(t)
	integration := setupDotaTree(t, f)

	manual := decode[setup.ManualInstructions](t, f.do(http.MethodPost, "/setup/gsi/install-manual", nil))
	wantStatus(t, f.do(http.MethodPost, "/setup/gsi/install", nil), http.StatusOK)

	written, err := os.ReadFile(filepath.Join(integration, setup.CfgFileName))
	if err != nil {
		t.Fatal(err)
	}
	if manual.CfgFileName != setup.CfgFileName || manual.CfgBody != string(written) {
		t.Fatalf("manual body differs from the installed cfg:\n%s\n---\n%s", manual.CfgBody, written)
	}
	if manual.TargetDir == nil || *manual.TargetDir != integration {
		t.Fatalf("target dir = %v, want %s", manual.TargetDir, integration)
	}
}

func TestTheManualInstructionsWorkWithoutDota(t *testing.T) {
	f := newFixture(t)

	rec := f.do(http.MethodPost, "/setup/gsi/install-manual", nil)

	wantStatus(t, rec, http.StatusOK)
	manual := decode[setup.ManualInstructions](t, rec)
	if manual.TargetDir != nil || manual.CfgBody == "" || !strings.Contains(rec.Body.String(), `"targetDir":null`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// The setup page names the listener from this rather than from a port of its own, so the address it
// shows is the one in the cfg, whatever port this build listens on.
func TestTheSetupPageLearnsTheListenerTheCfgPointsAt(t *testing.T) {
	f := newFixture(t)

	rec := f.get("/setup/gsi")

	wantStatus(t, rec, http.StatusOK)
	if body := strings.TrimSpace(rec.Body.String()); body != `{"listenerUri":"http://127.0.0.1:3223/gsi"}` {
		t.Fatalf("body = %s", body)
	}
	manual := decode[setup.ManualInstructions](t, f.do(http.MethodPost, "/setup/gsi/install-manual", nil))
	if !strings.Contains(manual.CfgBody, `"http://127.0.0.1:3223/gsi"`) {
		t.Fatalf("the cfg points elsewhere:\n%s", manual.CfgBody)
	}
}

// Reading the address must not mint a token: the receiver demands one as soon as it's saved.
func TestNamingTheListenerLeavesTheTokenAlone(t *testing.T) {
	f := newFixture(t)

	wantStatus(t, f.get("/setup/gsi"), http.StatusOK)

	if token := f.config.Get().GSIAuthToken; token != "" {
		t.Fatalf("token = %q, want none minted", token)
	}
}
