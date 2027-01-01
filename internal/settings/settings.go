// Package settings reads and writes the user's settings as settings.json in the data directory, the
// same file and shape as 0.1.x so the one-time import at cut-over is a copy.
package settings

import (
	"bytes"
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
	// with a user's own OBS. It is the port 0.1.x gave its OBS, so the settings and the firewall rule
	// of an install that updates into this app already name it.
	ManagedOBSPort = 4466

	// BuiltinMicrophoneID and BuiltinDesktopID are the reserved ids of the two mixer rows that always
	// exist. A row shows up in the UI whether or not it's capturing, so nothing is ever captured
	// invisibly, and they start off so a fresh recording leaks neither the mic nor the desktop mix.
	BuiltinMicrophoneID = "builtin-microphone"
	BuiltinDesktopID    = "builtin-desktop"

	fileName  = "settings.json"
	tmpSuffix = ".tmp"
	bakSuffix = ".bak"
)

// AudioSource is one audio capture in the recording. The JSON shape is frozen: the renderer sends and
// reads exactly these keys. Kind is one of application, output or input; Target selects the device or
// process and may be blank; Volume is a 0 to 100 percentage. Muted is the mixer's Off: the app
// creates no OBS input for such a source.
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
	// RecordWatchedGames is another key 0.1.x doesn't have, so it's left out while it's off.
	RecordWatchedGames bool `json:"recordWatchedGames,omitempty"`

	// unknown holds the keys of the file that no setting above takes, a newer version's, each with
	// its value as it was written. They are written back after the settings, as 0.1.x writes back the
	// ones it doesn't know. Left out, the first save would take them from a file that the version
	// they belong to may read again: someone who goes back to it, or on to it, would find those
	// settings at their defaults.
	unknown map[string]json.RawMessage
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
	c.unknown = maps.Clone(s.unknown)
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

// readOrNil parses a settings file, or returns nil when it is absent or unreadable, which has Load
// try the backup and then the defaults, as 0.1.x does with a file it can't read.
func readOrNil(path string, logger *slog.Logger) *Settings {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	parsed, err := Decode(content, logger.With("file", filepath.Base(path)))
	if err != nil {
		logger.Warn("settings: unreadable", "file", filepath.Base(path), "reason", err)
		return nil
	}
	return parsed
}

// Decode reads the content of a settings.json over the defaults, so a key the file doesn't have keeps
// its default. It returns an error, naming the key, for a file 0.1.x couldn't read either.
//
// It reads keys and numbers the way 0.1.x's Jackson does, in the settings and in each archive drive
// and audio source alike. A key counts only under its exact name: encoding/json matches keys ignoring
// case and lets the last one win, so a hand edit that left "retentionCapGB": 40 beside
// "retentionCapGb": 400 had this app sweep to 40 GB where 0.1.x keeps 400. Such a key is left out and
// logged, and never makes the file unreadable. A number setting also takes a whole number in quotes,
// and a number with a fraction, cut to a whole one, as Jackson takes them, so a hand edit that wrote
// "500" or 400.0 is the cap 0.1.x uses. Any other value that doesn't fit its setting makes the whole
// file unreadable, as it does in 0.1.x, so the caller falls back to the backup: dropped on its own, a
// setting could be the archive drives, and with none the sweeper deletes what it would have moved.
// Errors and logs name keys, never values, which can be tokens.
//
// A key of the file itself that no setting takes is kept as it is and written back by a save. One
// inside an archive drive or an audio source is not, and neither is it in 0.1.x.
func Decode(content []byte, logger *slog.Logger) (*Settings, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	parsed := defaults()
	if err := decodeInto(content, reflect.ValueOf(&parsed).Elem(), "", logger); err != nil {
		return nil, err
	}
	parsed.unknown = unknownKeys(content)
	return &parsed, nil
}

// unknownKeys returns the keys of a settings file that no setting takes, each with its value as
// written, or nil when there are none. A key that only differs from a setting's in letter case is
// not among them: decodeInto has logged it, and written back it would sit beside the setting for a
// reader that ignores case to take in its place, which is why 0.1.x drops such a key too.
func unknownKeys(content []byte) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(content, &fields) != nil {
		return nil
	}
	declared := jsonKeys(reflect.TypeFor[Settings]())
	var unknown map[string]json.RawMessage
	for name, value := range fields {
		if _, known := declared[name]; known {
			continue
		}
		differsInCaseOnly := false
		for setting := range declared {
			if strings.EqualFold(name, setting) {
				differsInCaseOnly = true
				break
			}
		}
		if differsInCaseOnly {
			continue
		}
		if unknown == nil {
			unknown = map[string]json.RawMessage{}
		}
		unknown[name] = value
	}
	return unknown
}

// encode is the content of a settings.json: the settings in their order, then the keys this build
// has no setting for, by name. With none of those it is what it always was, byte for byte.
func encode(s *Settings) ([]byte, error) {
	content, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if len(s.unknown) > 0 {
		rest, err := json.Marshal(s.unknown)
		if err != nil {
			return nil, err
		}
		// Two objects into one: all of the first but its closing brace, a comma, and all of the
		// second but its opening one. Neither is empty.
		content = append(append(content[:len(content)-1], ','), rest[1:]...)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, content, "", "  "); err != nil {
		return nil, err
	}
	return indented.Bytes(), nil
}

// unreadableError names the key whose value made a settings file unreadable, and never the value.
type unreadableError struct{ key string }

func (e unreadableError) Error() string {
	if e.key == "" {
		return "it isn't a JSON object"
	}
	return fmt.Sprintf("the value of %s doesn't fit that setting", e.key)
}

// decodeInto decodes raw into v, which holds the value to start from, under the rules of Decode. key
// is where v is in the file, for the logs and errors. A null leaves a number, a string or a struct as
// it was and empties a list or a pointer, as encoding/json does.
func decodeInto(raw json.RawMessage, v reflect.Value, key string, logger *slog.Logger) error {
	if string(bytes.TrimSpace(raw)) == "null" {
		if kind := v.Kind(); kind == reflect.Slice || kind == reflect.Pointer {
			v.SetZero()
		}
		return nil
	}
	switch v.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return unreadableError{key}
		}
		declared := jsonKeys(v.Type())
		for _, name := range slices.Sorted(maps.Keys(fields)) {
			index, ok := declared[name]
			if !ok {
				// Any other key is one this build doesn't have, a newer version's say. Nothing reads it
				// here, and Decode keeps the ones of the file itself to write them back.
				for setting := range declared {
					if strings.EqualFold(name, setting) {
						logger.Warn("settings: ignored a key that only differs from a setting's in letter case",
							"key", within(key, name), "setting", setting)
						break
					}
				}
				continue
			}
			if err := decodeInto(fields[name], v.Field(index), within(key, name), logger); err != nil {
				return err
			}
		}
		return nil
	case reflect.Slice:
		var elements []json.RawMessage
		if json.Unmarshal(raw, &elements) != nil {
			return unreadableError{key}
		}
		decoded := reflect.MakeSlice(v.Type(), len(elements), len(elements))
		for i, element := range elements {
			if err := decodeInto(element, decoded.Index(i), fmt.Sprintf("%s[%d]", key, i), logger); err != nil {
				return err
			}
		}
		v.Set(decoded)
		return nil
	case reflect.Pointer:
		decoded := reflect.New(v.Type().Elem())
		if err := decodeInto(raw, decoded.Elem(), key, logger); err != nil {
			return err
		}
		v.Set(decoded)
		return nil
	case reflect.Int, reflect.Int64:
		n, ok := jacksonInteger(raw)
		if !ok || v.OverflowInt(n) {
			return unreadableError{key}
		}
		v.SetInt(n)
		return nil
	default:
		decoded := reflect.New(v.Type())
		if json.Unmarshal(raw, decoded.Interface()) != nil {
			return unreadableError{key}
		}
		v.Set(decoded.Elem())
		return nil
	}
}

// jsonKeys maps each key a struct's JSON has to its field.
func jsonKeys(t reflect.Type) map[string]int {
	keys := map[string]int{}
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			keys[name] = i
		}
	}
	return keys
}

// within is the key name has inside the value at key.
func within(key, name string) string {
	if key == "" {
		return name
	}
	return key + "." + name
}

// jacksonInteger reads a number setting's value as 0.1.x's Jackson does: a JSON number, cut toward
// zero to a whole one when it has a fraction (its ACCEPT_FLOAT_AS_INT), or a whole number in quotes.
func jacksonInteger(raw json.RawMessage) (int64, bool) {
	var quoted string
	if json.Unmarshal(raw, &quoted) == nil {
		n, err := strconv.ParseInt(strings.TrimSpace(quoted), 10, 64)
		return n, err == nil
	}
	var number json.Number
	if json.Unmarshal(raw, &number) != nil {
		return 0, false
	}
	if n, err := number.Int64(); err == nil {
		return n, true
	}
	f, err := number.Float64()
	if err != nil || f >= 1<<63 || f < -(1<<63) {
		return 0, false
	}
	return int64(f), true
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
		if err := writeFileDurably(s.file+bakSuffix, previous); err != nil {
			return fmt.Errorf("back up settings: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read settings before saving: %w", err)
	}
	return s.writePrimary(updated)
}

func (s *Store) writePrimary(updated *Settings) error {
	content, err := encode(updated)
	if err != nil {
		return fmt.Errorf("encode settings: %w", err)
	}
	tmp := s.file + tmpSuffix
	if err := writeFileDurably(tmp, content); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write settings: %w", err)
	}
	if err := os.Rename(tmp, s.file); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replace settings: %w", err)
	}
	return nil
}

// writeFileDurably writes content to path and has Windows put it on the disk before the file is
// closed. Renamed into place before its bytes are written, a file can come back empty after a power
// cut, and with the backup torn the same way Load falls back to the defaults: a 50 GB cap and no
// archive drives, so the sweeper deletes what it would have archived.
func writeFileDurably(path string, content []byte) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := out.Write(content); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
