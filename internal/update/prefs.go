package update

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	// PrefsFileName is the app-level preferences file, the same name 0.1.x kept in its userData.
	PrefsFileName = "app-prefs.json"

	// PrefAutoUpdate downloads updates in the background and installs one once the app sits idle in
	// the tray. It defaults on, so people stay current without opting in.
	PrefAutoUpdate = "autoUpdate"

	// PrefLaunchAtLogin starts the app hidden in the tray at sign-in. It defaults off.
	PrefLaunchAtLogin = "launchAtLogin"
)

// Prefs is the app-level preferences file: desktop concerns such as auto-update and launch at login,
// kept apart from the recorder's settings because the shell reads them before anything else is up.
//
// Every read goes to the file, so two Prefs over the same directory can't overwrite each other with a
// stale copy; sharing one is still the plan. A missing or unreadable file reads as the defaults, and
// a rewrite keeps every key it doesn't know.
type Prefs struct {
	path string
	mu   sync.Mutex
}

// NewPrefs returns the preferences stored in dir. Nothing is read or created until first use.
func NewPrefs(dir string) *Prefs {
	return &Prefs{path: filepath.Join(dir, PrefsFileName)}
}

// Path is the preferences file.
func (p *Prefs) Path() string {
	return p.path
}

// AutoUpdate reports the auto-update preference. Anything but an explicit false is on.
func (p *Prefs) AutoUpdate() bool {
	return p.Bool(PrefAutoUpdate, true)
}

// SetAutoUpdate stores the auto-update preference and returns the value in effect afterwards, which
// is the old one if the file couldn't be written.
func (p *Prefs) SetAutoUpdate(on bool) bool {
	return p.SetBool(PrefAutoUpdate, on, true)
}

// LaunchAtLogin reports the launch-at-login preference. Only an explicit true is on.
func (p *Prefs) LaunchAtLogin() bool {
	return p.Bool(PrefLaunchAtLogin, false)
}

// SetLaunchAtLogin stores the launch-at-login preference and returns the value in effect afterwards.
func (p *Prefs) SetLaunchAtLogin(on bool) bool {
	return p.SetBool(PrefLaunchAtLogin, on, false)
}

// Bool reads a boolean preference. A missing key or a value that isn't a boolean reads as def.
func (p *Prefs) Bool(key string, def bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return boolOr(p.read()[key], def)
}

// SetBool stores a boolean preference and returns the value read back, so a failed write reports the
// value still in effect. def is what an absent key means.
func (p *Prefs) SetBool(key string, value, def bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	all := p.read()
	encoded, _ := json.Marshal(value)
	all[key] = encoded
	_ = p.write(all)
	return boolOr(p.read()[key], def)
}

// maxLegacyPrefs is far more than a preferences file holds. Anything larger isn't one.
const maxLegacyPrefs = 1 << 20

// AdoptLegacyPrefs copies 0.1.x's app-prefs.json from legacyDir into dir when dir has none, and
// reports whether it did. 0.1.x kept the file in Electron's own folder rather than beside
// settings.json, where this app looks, under the same name and with the same two keys. Without the
// copy, an install that updates into this app loses launch at sign-in without being told: the
// installer removes 0.1.x's sign-in entry, this app's default is off, and no match is recorded after
// the next restart until someone notices. Auto-update turned off would come back on the same way.
//
// It never replaces a file dir already has, so it happens once: from then on the preferences are this
// app's own, and what 0.1.x's folder holds no longer matters. A legacy file that isn't there is not
// an error. One that isn't a JSON object is left where it is: 0.1.x read such a file as its
// defaults, and so does Prefs with no file at all.
func AdoptLegacyPrefs(dir, legacyDir string) (bool, error) {
	target := filepath.Join(dir, PrefsFileName)
	if _, err := os.Lstat(target); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("look for %s: %w", target, err)
	}
	source := filepath.Join(legacyDir, PrefsFileName)
	info, err := os.Stat(source)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for %s: %w", source, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxLegacyPrefs {
		return false, nil
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", source, err)
	}
	var keys map[string]json.RawMessage
	if json.Unmarshal(content, &keys) != nil || keys == nil {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Errorf("create %s: %w", dir, err)
	}
	// Through a temporary file, as Prefs writes: a crash mid-copy must not leave half a file that
	// then counts as this app's own and is never copied again.
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("copy %s: %w", source, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("copy %s: %w", source, err)
	}
	return true, nil
}

func boolOr(raw json.RawMessage, def bool) bool {
	var b bool
	if raw == nil || json.Unmarshal(raw, &b) != nil {
		return def
	}
	return b
}

func (p *Prefs) read() map[string]json.RawMessage {
	all := map[string]json.RawMessage{}
	data, err := os.ReadFile(p.path)
	if err != nil {
		return all
	}
	if json.Unmarshal(data, &all) != nil || all == nil {
		return map[string]json.RawMessage{}
	}
	return all
}

// write replaces the file through a temporary one, so a crash mid-write can't leave half a file.
func (p *Prefs) write(all map[string]json.RawMessage) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(all); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
