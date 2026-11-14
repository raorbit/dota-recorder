package setup

import (
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// installerWithDota is an installer whose registry points at a fake Steam holding Dota.
func installerWithDota(t *testing.T) (*Installer, string) {
	t.Helper()
	steam := t.TempDir()
	dota := makeDotaLibrary(t, steam, "dota 2 beta")
	return newInstaller(t, steamAt(steam), ""), dota
}

func TestTheCfgIsWrittenIntoTheDiscoveredDotaFolder(t *testing.T) {
	installer, dota := installerWithDota(t)

	result, err := installer.Install()
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dota, "game", "dota", "cfg", "gamestate_integration", "gamestate_integration_dotarec_go.cfg")
	if !result.Installed || *result.DotaDir != dota || *result.CfgPath != cfg {
		t.Fatalf("result = %+v, want %q and %q", result, dota, cfg)
	}
	body := readFile(t, cfg)
	if !strings.Contains(body, `"uri"           "http://127.0.0.1:3323/gsi"`) {
		t.Fatalf("cfg does not point at the GSI port:\n%s", body)
	}
	token := installer.settings.Get().GSIAuthToken
	if strings.TrimSpace(token) == "" {
		t.Fatal("no token was persisted")
	}
	if !strings.Contains(body, `"token"     "`+token+`"`) {
		t.Fatalf("cfg does not carry the persisted token:\n%s", body)
	}
}

func TestTheTokenIsMintedOnceAndReused(t *testing.T) {
	installer, _ := installerWithDota(t)

	if _, err := installer.Install(); err != nil {
		t.Fatal(err)
	}
	first := installer.settings.Get().GSIAuthToken
	if _, err := installer.Install(); err != nil {
		t.Fatal(err)
	}
	if again := installer.settings.Get().GSIAuthToken; again != first {
		t.Fatalf("a second install re-minted the token: %q then %q", first, again)
	}
}

func TestInstallReportsNotFoundWhenDotaIsMissing(t *testing.T) {
	installer := newInstaller(t, noSteam(), "")

	result, err := installer.Install()
	if err != nil {
		t.Fatal(err)
	}
	if result.Installed || result.DotaDir != nil || result.CfgPath != nil {
		t.Fatalf("result = %+v", result)
	}
	if token := installer.settings.Get().GSIAuthToken; token != "" {
		t.Fatalf("a token %q was persisted with no cfg carrying it", token)
	}
}

// Unserialized, racing first installs each mint a token: the last cfg write wins on disk while the
// first persist wins in settings, and the receiver drops every frame.
func TestConcurrentFirstInstallsAgreeOnOneToken(t *testing.T) {
	installer, dota := installerWithDota(t)

	const racers = 8
	start := make(chan struct{})
	errs := make(chan error, racers)
	var wg sync.WaitGroup
	for range racers {
		wg.Go(func() {
			<-start
			_, err := installer.Install()
			errs <- err
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	persisted := installer.settings.Get().GSIAuthToken
	body := readFile(t, cfgPath(dota))
	if persisted == "" || !strings.Contains(body, persisted) {
		t.Fatalf("cfg and settings disagree on the token %q:\n%s", persisted, body)
	}
}

func TestManualInstructionsMatchTheInstalledCfgByteForByte(t *testing.T) {
	installer, dota := installerWithDota(t)

	if _, err := installer.Install(); err != nil {
		t.Fatal(err)
	}
	written := readFile(t, cfgPath(dota))
	manual, err := installer.ManualInstructions()
	if err != nil {
		t.Fatal(err)
	}
	if manual.CfgFileName != "gamestate_integration_dotarec_go.cfg" {
		t.Fatalf("file name %q", manual.CfgFileName)
	}
	if manual.CfgBody != written {
		t.Fatalf("manual body differs from the installed cfg:\n%s\nvs\n%s", manual.CfgBody, written)
	}
	if want := filepath.Join(dota, "game", "dota", "cfg", "gamestate_integration"); manual.TargetDir == nil || *manual.TargetDir != want {
		t.Fatalf("target dir %v, want %q", manual.TargetDir, want)
	}
}

// The user places this cfg themselves, so its token has to be persisted already.
func TestManualInstructionsWithoutDotaPersistTheTokenAndHaveNoTargetDir(t *testing.T) {
	installer := newInstaller(t, noSteam(), "")

	manual, err := installer.ManualInstructions()
	if err != nil {
		t.Fatal(err)
	}
	if manual.TargetDir != nil {
		t.Fatalf("target dir %q", *manual.TargetDir)
	}
	token := installer.settings.Get().GSIAuthToken
	if token == "" || !strings.Contains(manual.CfgBody, `"token"     "`+token+`"`) {
		t.Fatalf("token %q not in the manual cfg:\n%s", token, manual.CfgBody)
	}
}

// Both apps feed from the same gamestate_integration folder until cut-over.
func TestTheLegacyCfgIsLeftUntouched(t *testing.T) {
	installer, dota := installerWithDota(t)
	legacy := filepath.Join(dota, "game", "dota", "cfg", "gamestate_integration", "gamestate_integration_dotarec.cfg")
	writeFile(t, legacy, "legacy cfg\n")

	if _, err := installer.Install(); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.ManualInstructions(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, legacy); got != "legacy cfg\n" {
		t.Fatalf("the 0.1.x cfg changed to %q", got)
	}
}

func TestTheCfgKeepsTheTemplateAndTenHertzTimings(t *testing.T) {
	installer := newInstaller(t, noSteam(), "")
	want := "\"dota-recorder-go\"\n" +
		"{\n" +
		"    \"uri\"           \"http://127.0.0.1:3323/gsi\"\n" +
		"    \"timeout\"       \"5.0\"\n" +
		"    \"buffer\"        \"0.1\"\n" +
		"    \"throttle\"      \"0.1\"\n" +
		"    \"heartbeat\"     \"10.0\"\n" +
		"    \"auth\"\n" +
		"    {\n" +
		"        \"token\"     \"abc\"\n" +
		"    }\n" +
		"    \"data\"\n" +
		"    {\n" +
		"        \"provider\"  \"1\"\n" +
		"        \"map\"       \"1\"\n" +
		"        \"player\"    \"1\"\n" +
		"        \"hero\"      \"1\"\n" +
		"    }\n" +
		"}\n"

	if got := installer.renderCfg("abc"); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestAMintedTokenIsTwentyFourURLSafeCharacters(t *testing.T) {
	token := generateToken()
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{24}$`).MatchString(token) {
		t.Fatalf("token %q", token)
	}
	if generateToken() == token {
		t.Fatal("two mints gave the same token")
	}
}

func TestAnExistingTokenIsKeptByTheFirstInstall(t *testing.T) {
	installer, dota := installerWithDota(t)
	if err := installer.persistToken("already-set"); err != nil {
		t.Fatal(err)
	}

	if _, err := installer.Install(); err != nil {
		t.Fatal(err)
	}
	if got := installer.settings.Get().GSIAuthToken; got != "already-set" {
		t.Fatalf("token became %q", got)
	}
	if !strings.Contains(readFile(t, cfgPath(dota)), `"already-set"`) {
		t.Fatal("cfg does not carry the existing token")
	}
}

func TestTheListenerURIIsTheOneTheCfgCarries(t *testing.T) {
	// The setup screen names this address; a user checking the cfg by hand must find the same one.
	installer := newInstaller(t, noSteam(), "")
	if got, want := installer.ListenerURI(), "http://127.0.0.1:3323/gsi"; got != want {
		t.Fatalf("listener = %s, want %s", got, want)
	}
	if body := installer.renderCfg("abc"); !strings.Contains(body, `"uri"           "`+installer.ListenerURI()+`"`) {
		t.Fatalf("cfg does not carry the listener %s:\n%s", installer.ListenerURI(), body)
	}
}
