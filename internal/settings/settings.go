// Package settings reads and writes the user's settings as settings.json in the data directory, the
// same file and shape as 0.1.x so the one-time import at cut-over is a copy.
package settings

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// ManagedOBSPort is the obs-websocket port of the app's own OBS. It's private so it never clashes
	// with a user's own OBS or with 0.1.x, which uses 4466.
	ManagedOBSPort = 4467

	// BuiltinMicrophoneID and BuiltinDesktopID are the reserved ids of the two mixer rows that always
	// exist. A row shows up in the UI whether or not it's capturing, so nothing is ever captured
	// invisibly, and they start muted so a fresh recording leaks neither the mic nor the desktop mix.
	BuiltinMicrophoneID = "builtin-microphone"
	BuiltinDesktopID    = "builtin-desktop"

	fileName  = "settings.json"
	tmpSuffix = ".tmp"
	bakSuffix = ".bak"
)

// AudioSource is one audio capture in the recording. The JSON shape is frozen: the renderer sends and
// reads exactly these keys. Kind is one of application, output or input; Target selects the device or
// process and may be blank; Volume is a 0 to 100 percentage.
type AudioSource struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Label  string `json:"label"`
	Volume int    `json:"volume"`
	Muted  bool   `json:"muted"`
}

// StorageLocation is one archive drive and its disk budget.
type StorageLocation struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	CapGB int    `json:"capGb"`
}

// MaxCapGB is the largest drive cap a save accepts, in GiB. It is 0.1.x's limit, a Java int: 0.1.x
// can't read a settings.json holding anything larger and would start over from its defaults.
const MaxCapGB = math.MaxInt32

// CapBytes is a cap in GiB as bytes, and zero for a cap that isn't positive. It saturates rather than
// wraps: a cap too large for an int64, which only a hand-edited settings.json can hold, must read as
// unlimited, not as a negative budget that has retention delete every recording it may.
func CapBytes(capGB int) int64 {
	const bytesPerGB = 1024 * 1024 * 1024
	if capGB <= 0 {
		return 0
	}
	if int64(capGB) > math.MaxInt64/bytesPerGB {
		return math.MaxInt64
	}
	return int64(capGB) * bytesPerGB
}

// Settings is the persisted shape. A Settings returned by Store.Get is shared between goroutines and
// must not be modified: change settings through Store.Update.
type Settings struct {
	Resolution string `json:"resolution"`
	// Encoder blank means auto: the OBS config writer probes the GPU each launch.
	Encoder             string            `json:"encoder"`
	FPS                 int               `json:"fps"`
	Quality             string            `json:"quality"`
	Format              string            `json:"format"`
	RetentionCapGB      int               `json:"retentionCapGb"`
	StorageLocations    []StorageLocation `json:"storageLocations"`
	OBSHost             string            `json:"obsHost"`
	OBSPort             int               `json:"obsPort"`
	OBSPassword         string            `json:"obsPassword"`
	VideoDir            string            `json:"videoDir"`
	PreviousVideoDirs   []string          `json:"previousVideoDirs"`
	PreviousArchiveDirs []string          `json:"previousArchiveDirs"`
	// ReadOnlyDirs are folders whose recordings the app plays but never deletes, moves or counts
	// toward a budget: a library imported from 0.1.x, which is still 0.1.x's to manage. 0.1.x has no
	// such key, and a 0.1.x from before its settings loader kept unknown keys refuses a file that
	// carries one, falling back to its defaults, so the key is left out whenever the list is empty.
	// Only a soak import into this app's own data folder fills it.
	ReadOnlyDirs   []string `json:"readOnlyDirs,omitempty"`
	AccountID      *int64   `json:"accountId"`
	OpenDotaAPIKey string   `json:"opendotaApiKey"`
	// GSIAuthToken blank accepts every frame, so a half-configured install never goes dark.
	GSIAuthToken string `json:"gsiAuthToken"`
	// AudioSources nil means a fresh install or a file predating the field, and only then is the
	// Dota capture seeded. An empty list is the user clearing every source and stays empty.
	AudioSources       []AudioSource `json:"audioSources"`
	AutoClipOnRampage  bool          `json:"autoClipOnRampage"`
	ClipPaddingSeconds int           `json:"clipPaddingSeconds"`
	RecordDemoMatches  bool          `json:"recordDemoMatches"`
}

func defaults() Settings {
	return Settings{
		Resolution:         "1920x1080",
		FPS:                30,
		Quality:            "Stream",
		Format:             "hybrid_mp4",
		RetentionCapGB:     50,
		OBSHost:            "127.0.0.1",
		OBSPort:            ManagedOBSPort,
		ClipPaddingSeconds: 8,
	}
}

// clone copies the settings deeply enough that mutating the copy can't reach the original.
func (s *Settings) clone() *Settings {
	c := *s
	c.StorageLocations = slices.Clone(s.StorageLocations)
	c.PreviousVideoDirs = slices.Clone(s.PreviousVideoDirs)
	c.PreviousArchiveDirs = slices.Clone(s.PreviousArchiveDirs)
	c.ReadOnlyDirs = slices.Clone(s.ReadOnlyDirs)
	c.AudioSources = slices.Clone(s.AudioSources)
	if s.AccountID != nil {
		account := *s.AccountID
		c.AccountID = &account
	}
	return &c
}

// Store holds the current settings and persists changes.
type Store struct {
	file    string
	log     *slog.Logger
	mu      sync.Mutex // serializes Update
	current atomic.Pointer[Settings]
}

// Load reads settings.json from dir, falling back to its backup and then to defaults, so a first run
// or a torn write always leaves a working app. defaultVideoDir fills a blank video folder.
func Load(dir, defaultVideoDir string, logger *slog.Logger) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create the settings directory: %w", err)
	}
	store := &Store{file: filepath.Join(dir, fileName), log: logger}

	loaded := readOrNil(store.file, logger)
	if loaded == nil {
		if loaded = readOrNil(store.file+bakSuffix, logger); loaded != nil {
			logger.Warn("settings: settings.json unreadable, recovered from its backup")
			// Heal the primary without rolling the backup, which is currently the only good copy.
			// Left corrupt, the next save would copy it over that backup.
			if err := store.writePrimary(loaded); err != nil {
				logger.Warn("settings: could not rewrite settings.json from the backup", "err", err)
			}
		}
	}
	if loaded == nil {
		fresh := defaults()
		loaded = &fresh
	}
	backfill(loaded, defaultVideoDir)
	store.current.Store(loaded)
	return store, nil
}

// readOrNil parses a settings file, or returns nil when it is absent, unreadable or not a JSON object.
func readOrNil(path string, logger *slog.Logger) *Settings {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	parsed, err := Decode(content, logger.With("file", filepath.Base(path)))
	if err != nil {
		return nil
	}
	return parsed
}

// Decode reads the content of a settings.json over the defaults, so a key the file doesn't have keeps
// its default. Only content that isn't a JSON object is an error.
//
// A key counts only when it is exactly one of the settings, as 0.1.x's reader has it. encoding/json
// matches keys ignoring case and lets the last one win, so a hand edit that left "retentionCapGB": 40
// beside "retentionCapGb": 400 would have this app sweep to 40 GB where 0.1.x keeps 400, and write 40
// back. A value of the wrong type costs only its own setting, which keeps its default: decoding the
// file as a whole, one stray value lost every setting, the archive drives, the account and the GSI
// token among them, and the next save wrote the defaults over the file. Each key left out is logged
// by name, never with its value, which can be a token.
func Decode(content []byte, logger *slog.Logger) (*Settings, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(content, &fields); err != nil {
		return nil, err
	}
	parsed := defaults()
	value := reflect.ValueOf(&parsed).Elem()
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		index, declared := declaredKeys[key]
		if !declared {
			// Any other key is one this build doesn't have, a newer 0.1.x's say, and is left out
			// as it always was.
			for name := range declaredKeys {
				if strings.EqualFold(key, name) {
					logger.Warn("settings: ignored a key that only differs from a setting's in letter case",
						"key", key, "setting", name)
					break
				}
			}
			continue
		}
		if !decodeField(fields[key], value.Field(index)) {
			logger.Warn("settings: ignored a value that doesn't fit its setting, which keeps its default", "key", key)
		}
	}
	return &parsed, nil
}

// declaredKeys maps each key of the settings file to its field in Settings.
var declaredKeys = func() map[string]int {
	keys := map[string]int{}
	fields := reflect.TypeFor[Settings]()
	for i := range fields.NumField() {
		if name, _, _ := strings.Cut(fields.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			keys[name] = i
		}
	}
	return keys
}()

// decodeField decodes raw into field, changing it only when the whole value decodes. It starts from
// the field's current value, so a null leaves a number or a string as it was, as encoding/json does.
func decodeField(raw json.RawMessage, field reflect.Value) bool {
	decode := func(raw []byte) bool {
		decoded := reflect.New(field.Type())
		decoded.Elem().Set(field)
		if json.Unmarshal(raw, decoded.Interface()) != nil {
			return false
		}
		field.Set(decoded.Elem())
		return true
	}
	if decode(raw) {
		return true
	}
	// 0.1.x reads a whole number in quotes as that number, so a cap a hand edit quoted works there,
	// and here it must not fall back to the 50 GB default.
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return false
	}
	text = strings.TrimSpace(text)
	if _, err := strconv.ParseInt(text, 10, 64); err != nil {
		return false
	}
	return decode([]byte(text))
}

// backfill repairs what a legacy or hand-edited file can leave out or zero.
func backfill(s *Settings, defaultVideoDir string) {
	base := defaults()
	if strings.TrimSpace(s.VideoDir) == "" {
		s.VideoDir = defaultVideoDir
	}
	if strings.TrimSpace(s.OBSHost) == "" {
		s.OBSHost = base.OBSHost
	}
	if s.OBSPort <= 0 {
		s.OBSPort = base.OBSPort
	}
	if s.FPS <= 0 {
		s.FPS = base.FPS
	}
	if strings.TrimSpace(s.Quality) == "" {
		s.Quality = base.Quality
	}
	if strings.TrimSpace(s.Format) == "" {
		s.Format = base.Format
	}
	if s.ClipPaddingSeconds <= 0 {
		s.ClipPaddingSeconds = base.ClipPaddingSeconds
	}
	if s.AudioSources == nil {
		// "::dota2.exe" is an encoded title:class:exe with only the exe filled in, which WASAPI process
		// capture resolves to the live Dota window. Game Capture needs the full triple instead.
		s.AudioSources = []AudioSource{{
			ID:     newID(),
			Kind:   "application",
			Target: "::dota2.exe",
			Label:  "Dota 2",
			Volume: 100,
		}}
	}
	s.AudioSources = ensureBuiltinRow(s.AudioSources, BuiltinMicrophoneID, "input", "Microphone")
	s.AudioSources = ensureBuiltinRow(s.AudioSources, BuiltinDesktopID, "output", "Desktop audio")
	if s.StorageLocations == nil {
		s.StorageLocations = []StorageLocation{}
	}
	if s.PreviousVideoDirs == nil {
		s.PreviousVideoDirs = []string{}
	}
	if s.PreviousArchiveDirs == nil {
		s.PreviousArchiveDirs = []string{}
	}
}

func ensureBuiltinRow(sources []AudioSource, id, kind, label string) []AudioSource {
	for _, source := range sources {
		if source.ID == id {
			return sources
		}
	}
	return append(sources, AudioSource{ID: id, Kind: kind, Target: "default", Label: label, Volume: 100, Muted: true})
}

// NormalizePath is the canonical form used to compare storage paths: absolute, cleaned and lowercase,
// because Windows paths are case-insensitive.
func NormalizePath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = filepath.Clean(path)
	}
	return strings.ToLower(absolute)
}

// newID returns a random RFC 4122 version 4 UUID.
func newID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails: crypto/rand aborts the program rather than return an error
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Get returns the current settings. Treat the result as read-only.
func (s *Store) Get() *Settings {
	return s.current.Load()
}

// Update applies mutate to a private copy and persists it. Readers see the old settings or the new
// ones whole, never a half-applied state. On a failed save the settings don't change.
func (s *Store) Update(mutate func(*Settings)) error {
	return s.Try(func(next *Settings) error {
		mutate(next)
		return nil
	})
}

// Try is Update for a change that can be refused. When mutate returns an error nothing is saved and
// that error comes back unchanged, so a check that has to see the latest settings can run under the
// same lock as the change it guards.
func (s *Store) Try(mutate func(*Settings) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := s.current.Load().clone()
	if err := mutate(next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.current.Store(next)
	return nil
}

// save rolls the last good file to a one-deep backup and then replaces it atomically, so a crash
// mid-write can only leave the discardable temp file or the intact old one. A truncated settings.json
// would otherwise cost the user their tokens.
func (s *Store) save(updated *Settings) error {
	previous, err := os.ReadFile(s.file)
	if err == nil {
		if err := os.WriteFile(s.file+bakSuffix, previous, 0o644); err != nil {
			return fmt.Errorf("back up settings: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read settings before saving: %w", err)
	}
	return s.writePrimary(updated)
}

func (s *Store) writePrimary(updated *Settings) error {
	content, err := json.MarshalIndent(updated, "", "  ")
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	tmp := s.file + tmpSuffix
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return fmt.Errorf("write settings: %w", err)
	}
	if err := os.Rename(tmp, s.file); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replace settings: %w", err)
	}
	return nil
}
