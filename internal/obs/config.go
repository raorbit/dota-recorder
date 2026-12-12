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

	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/procs"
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

	// diskSpace reads the free space OBS checks before a record start. A test swaps it to fake a
	// nearly full drive.
	diskSpace func(path string) (free, total uint64, err error)

	mu sync.Mutex
	// autoEncoder is the probe's pick for this process, and x264 once FallBackToX264 found OBS can't
	// open that one, until an encoder change in Settings drops that (DropAutoEncoderFallback).
	autoEncoder string
	// autoEncoderFallbackFrom is the probed encoder FallBackToX264 replaced with x264, or blank while
	// Auto runs the one it picked.
	autoEncoderFallbackFrom string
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
		diskSpace: procs.DiskSpace,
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
// on the next launch. FallBackToX264 replaces the cached answer, so every later write keeps x264.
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

var (
	_ fsm.EncoderFallback      = (*ConfigWriter)(nil)
	_ fsm.EncoderFallbackState = (*ConfigWriter)(nil)
)

// obsMinFreeBytes is the free space below which OBS 32.1.2 turns a record start down: 50 MB
// (MBYTES_LEFT_STOP_REC, in MiB, in OBSBasic_Recording.cpp).
const obsMinFreeBytes = 50 << 20

// FallBackToX264 switches an auto-picked hardware encoder to x264 for the rest of this process and
// rewrites basic.ini, for an encoder OBS offers but can't open. OBS offers QSV on any Intel GPU, and
// AMF after a check that never opens an encode session, while its own x264 fallback only replaces an
// encoder it didn't register. When the one it offers then fails to open, every record start shows an
// error dialog in OBS and never starts the output, restart or not; some drivers crash OBS there
// instead. The state machine asks once a second run of OBS in a row fails that way, or as soon as an
// OBS crashed while it started recording. The profile names the one token as both the recording and
// the streaming encoder, and the default Stream quality records with the latter, so both switch. A
// running OBS keeps the profile it loaded, so x264 records from the next OBS launched: the caller's
// restart, or the supervisor's relaunch of an OBS that crashed.
//
// Nothing is switched while the video folder is missing (an unplugged drive), or its drive has under
// obsMinFreeBytes free. OBS turns a start down for either before it opens any encoder, on every run,
// so it looks just like an encoder that can't open, and switching then would only CPU-encode every
// match for the rest of the process once the folder is back. That is logged instead, and the next call
// checks again. A folder that exists but OBS can't write into (read-only media, changed permissions,
// Controlled Folder Access) isn't told apart: OBS opens the encoder before it fails to create the
// file, so those starts still bring the switch.
//
// Only Auto is switched. An encoder picked in Settings is the user's: it's kept, and the failure
// logged. Settings aren't touched, so the UI keeps showing Auto, and the next launch probes the GPU
// again, since a driver update may have fixed the encoder by then. The switch holds that long, which
// can be days of a tray session, so the Settings page says Auto fell back (AutoEncoderFallbackFrom),
// and an encoder changed there drops it (DropAutoEncoderFallback).
//
// It reports whether the profile now names x264 where it named a hardware encoder. It reports false
// when there was nothing to switch, the folder can't take a recording, or the profile couldn't be
// written; the probed encoder is then kept, so the next call tries again.
func (w *ConfigWriter) FallBackToX264() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	s := w.settings.Get()
	if refusal := w.folderRefusal(s.VideoDir); refusal != "" {
		w.log.Warn("obs: not switching the encoder to x264: " + refusal)
		return false
	}
	if strings.TrimSpace(s.Encoder) != "" {
		if s.Encoder != encoderX264 {
			w.log.Warn("obs: OBS fails to start recording with the encoder picked in Settings; keeping it. Set the encoder to Auto or x264 if matches stop recording",
				"encoder", s.Encoder)
		}
		return false
	}
	probed := w.resolveEncoder(s)
	if probed == encoderX264 {
		return false // already on the encoder every PC can run
	}
	w.autoEncoder = encoderX264
	if err := w.writeProfile(); err != nil {
		// With x264 left cached, the next call would find nothing to switch while basic.ini still named
		// the encoder OBS can't open.
		w.autoEncoder = probed
		w.log.Warn("obs: could not switch the OBS profile to x264", "from", probed, "err", err)
		return false
	}
	w.autoEncoderFallbackFrom = probed
	w.log.Warn("obs: switching the encoder from the auto-picked one to x264 until the app restarts: OBS fails to start recording with it (an encoder it offers but can't open, e.g. on an outdated GPU driver)",
		"from", probed)
	return true
}

// AutoEncoderFallbackFrom names the hardware encoder Auto picked and FallBackToX264 replaced with x264
// because OBS couldn't start recording with it, or returns blank while Auto runs the one it picked.
func (w *ConfigWriter) AutoEncoderFallbackFrom() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.autoEncoderFallbackFrom
}

// DropAutoEncoderFallback drops the switch FallBackToX264 made, for an encoder the user changed in
// Settings: their pick applies as picked, and going back to Auto tries the encoder it probed again, as
// a restart of the app would. The caller rewrites the profile.
func (w *ConfigWriter) DropAutoEncoderFallback() {
	w.mu.Lock()
	defer w.mu.Unlock()
	probed := w.autoEncoderFallbackFrom
	if probed == "" {
		return
	}
	w.autoEncoder = probed
	w.autoEncoderFallbackFrom = ""
	w.log.Info("obs: the encoder was changed in Settings; auto picks the probed one again instead of x264", "encoder", probed)
}

// folderRefusal says why OBS would turn down a record start into folder before it opens any encoder,
// or returns blank when it wouldn't or that can't be told. OBS 32.1.2's StartRecording checks two
// things first: that the folder exists (OutputPathValid, which asks QDir(path).exists()), and that its
// drive has obsMinFreeBytes free to this user (LowDiskSpace, which reads the bytes available to the
// caller, as DiskSpace does). Either failing shows an error dialog in OBS and starts nothing. A check
// that can't be made blames nothing, so a broken encoder is still switched.
func (w *ConfigWriter) folderRefusal(folder string) string {
	if strings.TrimSpace(folder) == "" {
		return ""
	}
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		return fmt.Sprintf("the video folder %s doesn't exist (is its drive unplugged?), and OBS won't record into a missing folder, whatever the encoder", folder)
	}
	free, _, err := w.diskSpace(folder)
	if err != nil {
		w.log.Debug("obs: could not read the video folder's free space", "dir", folder, "err", err)
		return ""
	}
	if free < obsMinFreeBytes {
		return fmt.Sprintf("the drive holding the video folder %s has %d MB free, and OBS won't record with under 50 MB free, whatever the encoder", folder, free>>20)
	}
	return ""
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

// noMonitoringDevice is the audio monitoring device the profile names: one that doesn't exist. The app
// never monitors audio, and the default device crashes OBS. While an Audio Output Capture records the
// device OBS monitors on, OBS's mixer keeps a bare pointer to that capture, and it clears the pointer
// on the audio thread some time after the capture is removed. The app removes its desktop capture after
// every match, and an audio tick that landed in between read freed memory. A device nothing matches
// means the pointer is never set. Present in OBS 32.1.2 and 33.0.3; the fix upstream is
// obsproject/obs-studio#14309. It can't be blank, because OBS then keeps the default.
const noMonitoringDevice = "dotarec-no-monitoring"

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
		"MONITOR_ID":  noMonitoringDevice,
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
