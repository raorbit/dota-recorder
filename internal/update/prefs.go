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
// It never replaces preferences dir already has, so it happens once: from then on the preferences
// are this app's own, and what 0.1.x's folder holds no longer matters. A file there that holds no
// preferences, empty or not a JSON object, is no such thing: a power cut right after the copy can
// leave one, and it would otherwise stand in the copy's way for good. A legacy file that isn't there
// is not an error. One that isn't a JSON object is left where it is: 0.1.x read such a file as its
// defaults, and so does Prefs with no file at all.
func AdoptLegacyPrefs(dir, legacyDir string) (bool, error) {
	target := filepath.Join(dir, PrefsFileName)
	switch existing, err := os.ReadFile(target); {
	case err == nil:
		var own map[string]json.RawMessage
		if json.Unmarshal(existing, &own) == nil && own != nil {
			return false, nil
		}
	case !errors.Is(err, os.ErrNotExist):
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
	if err := replaceFile(target, content); err != nil {
		return false, fmt.Errorf("copy %s: %w", source, err)
	}
	return true, nil
}

// replaceFile puts content at path through a temporary file, so a crash mid-write can't leave half a
// file there. The bytes are on disk before the rename: renamed first, a file can come back empty
// after a power cut.
func replaceFile(path string, content []byte) error {
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = out.Write(content)
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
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
	return replaceFile(p.path, buf.Bytes())
}
