package build

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/setup"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// The identity an installed 0.1.x has. Since step 4 of the cut-over this app carries it, so that an
// install updating into this app finds its library, its settings, its Dota cfg, its firewall rule and
// its Add/Remove Programs entry where 0.1.x left them. Each value is spelled out here, away from the
// constants, so that changing one by accident fails.
func TestTheAppCarriesTheIdentityAnInstalledLegacyVersionHas(t *testing.T) {
	dataDir, err := appinfo.DataDir()
	if err != nil {
		t.Fatal(err)
	}
	obsDir, err := appinfo.OBSDir()
	if err != nil {
		t.Fatal(err)
	}
	videoDir, err := appinfo.DefaultVideoDir()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ got, want string }{
		"the product name":       {appinfo.ProductName, "Dota 2 Recorder"},
		"the single-instance id": {appinfo.UniqueID, "dev.dotarec.recorder"},
		"the data folder":        {filepath.Base(dataDir), "dota-recorder"},
		"the OBS copy":           {filepath.Join(filepath.Base(filepath.Dir(obsDir)), filepath.Base(obsDir)), `dota-recorder\obs`},
		"the video folder":       {filepath.Base(videoDir), "Dota2Rec"},
		"the GSI port":           {strconv.Itoa(appinfo.GSIPort), "3223"},
		"the bridge port":        {strconv.Itoa(appinfo.BridgePort), "3224"},
		"the obs-websocket port": {strconv.Itoa(settings.ManagedOBSPort), "4466"},
		"the GSI cfg":            {setup.CfgFileName, "gamestate_integration_dotarec.cfg"},
		"the release repository": {appinfo.ReleaseOwner + "/" + appinfo.ReleaseRepo, "raorbit/dota-recorder"},
	} {
		if c.got != c.want {
			t.Errorf("%s is %q, and an installed 0.1.x has %q", name, c.got, c.want)
		}
	}

	script := readText(t, "windows/installer.nsi")
	for name, want := range map[string]string{
		"PRODUCT_NAME":        `"Dota 2 Recorder"`,
		"PRODUCT_EXE":         `"dotarec.exe"`,
		"PRODUCT_GUID":        `"` + legacyInstallerGUID(appinfo.UniqueID) + `"`,
		"UNINSTALL_KEY":       `"Software\Microsoft\Windows\CurrentVersion\Uninstall\${PRODUCT_GUID}"`,
		"OBS_WS_PORT":         "4466",
		"FIREWALL_RULE":       `"${PRODUCT_NAME} OBS WebSocket"`,
		"DEFAULT_INSTALL_DIR": `"$LOCALAPPDATA\Programs\Dota 2 Recorder"`,
	} {
		if got := nsisDefine(t, script, name); got != want {
			t.Errorf("installer.nsi defines %s as %s, and 0.1.x's installer has %s", name, got, want)
		}
	}
}

// electron-builder, which built 0.1.x's installer, names an app's registry keys after a version 5 UUID
// of its appId in a namespace of its own. The installer has to write the same keys, so the id it
// carries is checked against that derivation rather than against a copy of itself.
func legacyInstallerGUID(appID string) string {
	namespace, err := hex.DecodeString(strings.ReplaceAll("50e065bc-3134-11e6-9bab-38c9862bdaf3", "-", ""))
	if err != nil {
		panic(err)
	}
	sum := sha1.Sum(append(namespace, appID...))
	id := sum[:16]
	id[6] = id[6]&0x0f | 0x50
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func TestTheLegacyInstallerGUIDIsDerivedTheWayElectronBuilderDoesIt(t *testing.T) {
	// electron-builder 26.15.3's UUID.v5("dev.dotarec.recorder", ELECTRON_BUILDER_NS_UUID), run in the
	// 0.1.x tree.
	if got, want := legacyInstallerGUID("dev.dotarec.recorder"), "b759289b-bdaf-56dc-b0f9-867b779d4d9d"; got != want {
		t.Fatalf("derived %s, electron-builder derives %s", got, want)
	}
}

// The identity is written in more places than the Go constants: the installer, the exe's manifest and
// file properties, the window's page and its API client, two scripts and the issue template. None of
// them can import a constant, so this holds each to it. A value changed in one place and missed in
// another fails here.
func TestTheIdentityIsTheSameEverywhereItIsWritten(t *testing.T) {
	dataDir, err := appinfo.DataDir()
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Base(dataDir)
	bridge := strconv.Itoa(appinfo.BridgePort)
	gsi := strconv.Itoa(appinfo.GSIPort)
	obsPort := strconv.Itoa(settings.ManagedOBSPort)

	shellSource := readText(t, "../internal/shell/shell.go")
	class := regexp.MustCompile(`(?m)^const windowClass = "([^"]+)"$`).FindStringSubmatch(shellSource)
	if class == nil {
		t.Fatal("internal/shell/shell.go has no windowClass constant")
	}

	for _, c := range []struct {
		file string
		want []string
	}{
		{"windows/installer.nsi", []string{
			`!define PRODUCT_NAME "` + appinfo.ProductName + `"`,
			`!define OBS_WS_PORT ` + obsPort,
			`OutFile "..\..\bin\` + update.InstallerName("${VERSION}") + `"`,
			`RMDir /r "$APPDATA\` + data + `\webview2"`,
			`RMDir /r "$APPDATA\` + data + `\updates"`,
			`RMDir /r "$LOCALAPPDATA\` + data + `\obs"`,
			`RMDir "$LOCALAPPDATA\` + data + `"`,
		}},
		{"windows/info.json", []string{
			`"ProductName": "` + appinfo.ProductName + `"`,
			`"FileDescription": "` + appinfo.ProductName + `"`,
		}},
		{"windows/wails.exe.manifest", []string{`<assemblyIdentity type="win32" name="` + appinfo.UniqueID + `" `}},
		{"../frontend/index.html", []string{
			`<title>` + appinfo.ProductName + `</title>`,
			`connect-src 'self' http://127.0.0.1:` + bridge + ` ws://127.0.0.1:` + bridge + `;`,
			`img-src 'self' data: http://127.0.0.1:` + bridge + ` `,
			`media-src 'self' http://127.0.0.1:` + bridge + `;`,
		}},
		{"../frontend/src/api/client.ts", []string{
			`const DEFAULT_BRIDGE_BASE = 'http://127.0.0.1:` + bridge + `';`,
			`const DEFAULT_WS_URL = 'ws://127.0.0.1:` + bridge + `/ws';`,
		}},
		{"../frontend/src/api/wails-bridge.ts", []string{
			`const BRIDGE_BASE = 'http://127.0.0.1:` + bridge + `';`,
			`wsUrl: 'ws://127.0.0.1:` + bridge + `/ws',`,
		}},
		{"../scripts/gsi-replay.mjs", []string{
			`const PORT = Number(args.port ?? ` + gsi + `);`,
			`path.join(appData, '` + data + `', 'settings.json')`,
			`HOST, ` + bridge + `);`,
		}},
		{"../scripts/spike-gate.ps1", []string{
			`$windowClass = '` + class[1] + `'`,
			`$productName = '` + appinfo.ProductName + `'`,
			`Join-Path $env:APPDATA '` + data + `\log\dotarec.log'`,
			`-LocalPort ` + gsi + `, ` + bridge + ` `,
		}},
		{"../.github/ISSUE_TEMPLATE/bug_report.yml", []string{`%APPDATA%\` + data + `\log\`}},
		// The release a new one has to be newer than is the latest in the repository the updaters read.
		{"../.github/workflows/package.yml", []string{
			`gh api repos/` + appinfo.ReleaseOwner + `/` + appinfo.ReleaseRepo + `/releases/latest --jq .tag_name`,
			`task release:verify -- -tag "$GITHUB_REF_NAME" -latest "$latest"`,
		}},
	} {
		text := readText(t, c.file)
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s has no %s", c.file, want)
			}
		}
	}

	// The window may only talk to the bridge, so every loopback address in its page and its client is
	// the bridge's, or the one example in a comment of the address Dota posts to.
	loopback := regexp.MustCompile(`127\.0\.0\.1:(\d+)`)
	for _, file := range []string{"../frontend/index.html", "../frontend/src/api/client.ts", "../frontend/src/api/wails-bridge.ts"} {
		for _, match := range loopback.FindAllStringSubmatch(readText(t, file), -1) {
			if match[1] != bridge && match[1] != gsi {
				t.Errorf("%s names 127.0.0.1:%s, which is neither the bridge's port %s nor the GSI port %s", file, match[1], bridge, gsi)
			}
		}
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

// nsisDefine returns what a script !defines a name as, quotes and all.
func nsisDefine(t *testing.T, script, name string) string {
	t.Helper()
	match := regexp.MustCompile(`(?m)^!define ` + regexp.QuoteMeta(name) + ` (.+)$`).FindStringSubmatch(script)
	if match == nil {
		t.Fatalf("installer.nsi doesn't define %s", name)
	}
	return strings.TrimSpace(match[1])
}
