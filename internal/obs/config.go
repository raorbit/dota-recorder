package obs

import (
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

//go:embed profile-basic.ini
var profileTemplate string

// bundleTrees are the top-level directories an OBS portable zip ships, pruned wholesale before a
// version-bump re-copy. config/obs-studio and the markers are left alone.
var bundleTrees = []string{"bin", "data", "obs-plugins"}

// ConfigWriter configures the bundled portable OBS so the user never touches it: the credentials, the
// first-run copy, the websocket server and the recording profile. The scene and its capture are
// deliberately not written here: they're created over the websocket against a live OBS that validates
// them, rather than hand-authored as a fragile scene-collection file.
type ConfigWriter struct {
	layout    Layout
	settings  *settings.Store
	encoders  *EncoderProbe
	sourceDir string
	version   string
	log       *slog.Logger

	mu          sync.Mutex
	autoEncoder string
}

// ConfigWriterOptions wires a ConfigWriter. SourceDir is the read-only bundled OBS, and blank skips
// the copy. Version stamps the copy.
type ConfigWriterOptions struct {
	Layout    Layout
	Settings  *settings.Store
	Encoders  *EncoderProbe
	SourceDir string
	Version   string
	Logger    *slog.Logger
}

// NewConfigWriter returns a ConfigWriter.
func NewConfigWriter(opts ConfigWriterOptions) *ConfigWriter {
	return &ConfigWriter{
		layout:    opts.Layout,
		settings:  opts.Settings,
		encoders:  opts.Encoders,
		sourceDir: opts.SourceDir,
		version:   opts.Version,
		log:       opts.Logger,
	}
}

// Configure runs the whole idempotent setup.
func (w *ConfigWriter) Configure() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.ensureCredentials(); err != nil {
		return err
	}
	if err := w.firstRunCopy(); err != nil {
		return err
	}
	if err := w.writeWebsocketConfig(); err != nil {
		return err
	}
	if err := w.writeProfile(); err != nil {
		return err
	}
	// After the profile and best-effort: the profile is what records, and this only keeps a wizard
	// from opening, so its failure must not cost the profile.
	w.markFirstRunDone()
	w.log.Info("obs: auto-config ready", "root", w.layout.Root())
	return nil
}

// ApplyProfile rewrites only basic.ini, so a settings change is fresh for the next OBS launch. A live
// OBS keeps the profile it loaded.
func (w *ConfigWriter) ApplyProfile() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writeProfile()
}

func (w *ConfigWriter) ensureCredentials() error {
	return w.settings.Update(func(s *settings.Settings) {
		if strings.TrimSpace(s.OBSPassword) == "" {
			s.OBSPassword = generatePassword()
		}
		if s.OBSPort <= 0 {
			s.OBSPort = settings.ManagedOBSPort
		}
	})
}

// generatePassword returns a 24-character URL-safe token, 144 bits of entropy.
func generatePassword() string {
	var buf [18]byte
	rand.Read(buf[:]) // never fails: crypto/rand aborts the program rather than return an error
	return base64.RawURLEncoding.EncodeToString(buf[:])
}

// resolveEncoder returns the user's choice, or the GPU probe's for a blank "auto". The probe's answer
// is cached for this process but never saved, so the UI keeps showing Auto and a swapped GPU re-probes
// on the next launch.
func (w *ConfigWriter) resolveEncoder(s *settings.Settings) string {
	if strings.TrimSpace(s.Encoder) != "" {
		return s.Encoder
	}
	if w.autoEncoder == "" {
		w.autoEncoder = w.encoders.Detect()
		if w.autoEncoder == "" {
			w.autoEncoder = encoderX264
		}
	}
	return w.autoEncoder
}

func (w *ConfigWriter) firstRunCopy() error {
	if strings.TrimSpace(w.sourceDir) == "" {
		w.log.Debug("obs: no bundled OBS source set, skipping the first-run copy")
		return nil
	}
	sourceExe := NewLayout(w.sourceDir).OBS64()
	if !isFile(sourceExe) {
		w.log.Warn("obs: the bundled OBS has no bin/64bit/obs64.exe, skipping the copy", "source", w.sourceDir)
		return nil
	}
	if w.alreadyMaterialized() {
		return nil
	}
	if isFile(w.layout.OBS64()) {
		// A version bump: the copy only overwrites, so a file the new OBS dropped would linger and could
		// be loaded as a stale plugin.
		w.log.Info("obs: re-materializing a new OBS version, pruning stale files", "version", w.version)
		for _, tree := range bundleTrees {
			if err := os.RemoveAll(filepath.Join(w.layout.Root(), tree)); err != nil {
				return fmt.Errorf("prune %s: %w", tree, err)
			}
		}
	} else {
		w.log.Info("obs: materializing the bundled OBS", "version", w.version, "root", w.layout.Root())
	}
	if err := copyTree(w.sourceDir, w.layout.Root()); err != nil {
		return fmt.Errorf("copy the bundled OBS into %s: %w", w.layout.Root(), err)
	}
	if err := os.WriteFile(w.layout.PortableMarker(), nil, 0o644); err != nil {
		return fmt.Errorf("write the portable marker: %w", err)
	}
	if err := os.WriteFile(w.layout.VersionStamp(), []byte(w.version), 0o644); err != nil {
		return fmt.Errorf("write the version stamp: %w", err)
	}
	return nil
}

func (w *ConfigWriter) alreadyMaterialized() bool {
	if !isFile(w.layout.OBS64()) {
		return false
	}
	stamp, err := os.ReadFile(w.layout.VersionStamp())
	return err == nil && strings.TrimSpace(string(stamp)) == w.version
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, relative)
		if entry.IsDir() {
			return os.MkdirAll(destination, 0o755)
		}
		return copyOver(path, destination)
	})
}

func copyOver(source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.Create(target)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// websocketConfig uses obs-websocket's snake_case keys. server_enabled here is the durable enable.
type websocketConfig struct {
	AlertsEnabled  bool   `json:"alerts_enabled"`
	AuthRequired   bool   `json:"auth_required"`
	FirstLoad      bool   `json:"first_load"`
	ServerEnabled  bool   `json:"server_enabled"`
	ServerPassword string `json:"server_password"`
	ServerPort     int    `json:"server_port"`
}

func (w *ConfigWriter) writeWebsocketConfig() error {
	s := w.settings.Get()
	content, err := json.MarshalIndent(websocketConfig{
		AuthRequired:   true,
		ServerEnabled:  true,
		ServerPassword: s.OBSPassword,
		ServerPort:     s.OBSPort,
	}, "", "  ")
	if err != nil {
		return err
	}
	file := w.layout.WebsocketConfig()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return fmt.Errorf("create the websocket config directory: %w", err)
	}
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return fmt.Errorf("write the websocket config: %w", err)
	}
	return nil
}

// markFirstRunDone keeps a fresh install from opening OBS's auto-configuration wizard. OBS disables
// every output while the wizard is open, and with OBS in the tray nobody would see it. It merges into
// the file because OBS keeps its own state there.
func (w *ConfigWriter) markFirstRunDone() {
	file := w.layout.UserIni()
	current := ""
	content, err := os.ReadFile(file)
	switch {
	case err == nil:
		current = string(content)
	case !errors.Is(err, os.ErrNotExist):
		w.log.Warn("obs: could not read OBS's user config; its wizard may open on first launch", "err", err)
		return
	}
	updated := withFirstRunDone(current)
	if updated == current {
		return
	}
	if err := writeAtomically(file, updated); err != nil {
		w.log.Warn("obs: could not set FirstRun in OBS's user config; its wizard may open on first launch", "err", err)
	}
}

// utf8BOM is the byte-order mark OBS writes at the top of its config files.
const utf8BOM = "\xEF\xBB\xBF"

// withFirstRunDone returns ini with FirstRun=true in its [General] section, keeping OBS's byte-order
// mark and line endings.
func withFirstRunDone(ini string) string {
	bom := ""
	if strings.HasPrefix(ini, utf8BOM) {
		bom = utf8BOM
	}
	body := strings.TrimPrefix(ini, bom)
	eol := "\n"
	if strings.Contains(body, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")

	general := -1
	for i, line := range lines {
		if strings.EqualFold(strings.TrimSpace(line), "[General]") {
			general = i
			break
		}
	}
	if general < 0 {
		rest := ""
		if body != "" {
			rest = eol + body
		}
		return bom + "[General]" + eol + "FirstRun=true" + eol + rest
	}
	for i := general + 1; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "["); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "FirstRun=") {
			lines[i] = "FirstRun=true"
			return bom + strings.Join(lines, eol)
		}
	}
	lines = append(lines[:general+1], append([]string{"FirstRun=true"}, lines[general+1:]...)...)
	return bom + strings.Join(lines, eol)
}

var templateToken = regexp.MustCompile(`@([A-Z0-9_]+)@`)

// substituteTokens replaces every @TOKEN@ in one pass, so an inserted value is never re-scanned: the
// recording path is the user's and can legitimately contain another token's text. An unknown token is
// left as it is.
func substituteTokens(template string, values map[string]string) string {
	return templateToken.ReplaceAllStringFunc(template, func(match string) string {
		if value, ok := values[match[1:len(match)-1]]; ok {
			return value
		}
		return match
	})
}

func (w *ConfigWriter) writeProfile() error {
	s := w.settings.Get()
	width, height := ParseResolution(s.Resolution)
	fps := s.FPS
	if fps <= 0 {
		fps = 30
	}
	quality := s.Quality
	if strings.TrimSpace(quality) == "" {
		quality = "Stream"
	}
	format := s.Format
	if strings.TrimSpace(format) == "" {
		format = "hybrid_mp4"
	}
	ini := substituteTokens(profileTemplate, map[string]string{
		// OBS stores this in Qt's INI form, where a backslash is an escape: a raw Windows path is mangled
		// on read, OBS rejects it as a bad output path, and recording never starts.
		"REC_PATH": strings.ReplaceAll(s.VideoDir, `\`, `/`),
		// Written as both RecEncoder and StreamEncoder. At the "Stream" quality, the default, OBS records
		// with the streaming encoder and never reads RecEncoder, so without the second the probe and the
		// user's pick were ignored for OBS's own default. Its bitrate stays OBS's own Simple-output default.
		"REC_ENCODER": w.resolveEncoder(s),
		"BASE_CX":     strconv.Itoa(width),
		"BASE_CY":     strconv.Itoa(height),
		"OUT_CX":      strconv.Itoa(width),
		"OUT_CY":      strconv.Itoa(height),
		"FPS":         strconv.Itoa(fps),
		"REC_QUALITY": quality,
		"REC_FORMAT":  format,
	})
	if err := writeAtomically(w.layout.ProfileIni(), ini); err != nil {
		return fmt.Errorf("write the OBS profile: %w", err)
	}
	return nil
}

// writeAtomically can only leave the discardable temp file or the intact previous one. A truncated
// basic.ini would make OBS reject the profile and never start recording.
func writeAtomically(file, content string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// ParseResolution parses "1920x1080", falling back to 1080p on anything odd.
func ParseResolution(resolution string) (width, height int) {
	parts := strings.SplitN(strings.ToLower(resolution), "x", 2)
	if len(parts) == 2 {
		w, widthErr := strconv.Atoi(strings.TrimSpace(parts[0]))
		h, heightErr := strconv.Atoi(strings.TrimSpace(parts[1]))
		if widthErr == nil && heightErr == nil && w > 0 && h > 0 {
			return w, h
		}
	}
	return 1920, 1080
}
