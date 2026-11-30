package setup

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	// CfgFileName is the app's cfg, under the name 0.1.x gave it: an install that updates into this
	// app already has the file in Dota's folder, and installing it again rewrites that one.
	CfgFileName = "gamestate_integration_dotarec.cfg"

	// cfgSubdir is where Dota loads gamestate_integration cfgs from, under its install folder.
	cfgSubdir = `game\dota\cfg\gamestate_integration`
)

// Install finds Dota, writes the cfg and checks it by reading it back. The token is minted on the
// first install and persisted only once the cfg carrying it is safely on disk, so settings never
// demands a token that no cfg sends. Dota not found is a result, not an error; the error is a write
// that failed.
func (i *Installer) Install() (InstallResult, error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	dota, ok := i.FindDotaInstallDir()
	if !ok {
		return InstallResult{}, nil
	}
	token, ok := i.existingToken()
	if !ok {
		token = generateToken()
	}
	cfgFile := cfgPath(dota)
	body := i.renderCfg(token)
	if err := writeAndVerify(cfgFile, body); err != nil {
		return InstallResult{}, fmt.Errorf("write the GSI cfg %s: %w", cfgFile, err)
	}
	if err := i.persistToken(token); err != nil {
		return InstallResult{}, err
	}
	i.log.Info("setup: installed the GSI cfg", "path", cfgFile)
	return InstallResult{Installed: true, DotaDir: &dota, CfgPath: &cfgFile}, nil
}

// ManualInstructions returns the cfg body, identical to what Install writes, with its file name and
// the folder to put it in when Dota can be found. The user places this cfg, so the token is
// persisted up front rather than after a write of ours.
func (i *Installer) ManualInstructions() (ManualInstructions, error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	token, ok := i.existingToken()
	if !ok {
		token = generateToken()
	}
	if err := i.persistToken(token); err != nil {
		return ManualInstructions{}, err
	}
	token = i.settings.Get().GSIAuthToken

	instructions := ManualInstructions{CfgFileName: CfgFileName, CfgBody: i.renderCfg(token)}
	if dota, ok := i.FindDotaInstallDir(); ok {
		dir := filepath.Dir(cfgPath(dota))
		instructions.TargetDir = &dir
	}
	return instructions, nil
}

// ListenerURI is where the cfg tells Dota to post: this app's GSI receiver. The setup screen shows it
// from here rather than from a constant of its own, so the address it names is the one the cfg
// carries, through the cut-over that hands this app 0.1.x's port.
func (i *Installer) ListenerURI() string {
	return fmt.Sprintf("http://127.0.0.1:%d/gsi", i.port)
}

func cfgPath(dotaDir string) string {
	return filepath.Join(dotaDir, cfgSubdir, CfgFileName)
}

func writeAndVerify(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return err
	}
	readBack, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(readBack) != body {
		return errors.New("the cfg read back differs from what was written")
	}
	return nil
}

func (i *Installer) existingToken() (string, bool) {
	token := i.settings.Get().GSIAuthToken
	return token, strings.TrimSpace(token) != ""
}

// persistToken sets the token only when none is set, so it never replaces one.
func (i *Installer) persistToken(token string) error {
	err := i.settings.Update(func(s *settings.Settings) {
		if strings.TrimSpace(s.GSIAuthToken) == "" {
			s.GSIAuthToken = token
		}
	})
	if err != nil {
		return fmt.Errorf("save the GSI token: %w", err)
	}
	return nil
}

// generateToken returns 24 URL-safe characters, 144 random bits.
func generateToken() string {
	var b [18]byte
	rand.Read(b[:]) // never fails: crypto/rand aborts the program rather than return an error
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// renderCfg is the one template behind both the automatic and the manual install, so the two can't
// drift. It is byte for byte what 0.1.x wrote for the same token, block name included, so the cfg an
// updated install already has needs no rewrite. The cfg is Valve KeyValues: a 10 Hz throttle for
// sub-second liveness and marker offsets, the blocks the GSI receiver reads, and the token it checks
// so a spoofed local post can't drive a recording.
func (i *Installer) renderCfg(token string) string {
	return "\"dota-recorder\"\n" +
		"{\n" +
		"    \"uri\"           \"" + i.ListenerURI() + "\"\n" +
		"    \"timeout\"       \"5.0\"\n" +
		"    \"buffer\"        \"0.1\"\n" +
		"    \"throttle\"      \"0.1\"\n" +
		"    \"heartbeat\"     \"10.0\"\n" +
		"    \"auth\"\n" +
		"    {\n" +
		"        \"token\"     \"" + token + "\"\n" +
		"    }\n" +
		"    \"data\"\n" +
		"    {\n" +
		"        \"provider\"  \"1\"\n" +
		"        \"map\"       \"1\"\n" +
		"        \"player\"    \"1\"\n" +
		"        \"hero\"      \"1\"\n" +
		"    }\n" +
		"}\n"
}
