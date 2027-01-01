package bridge

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/obs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// A bad value here writes a broken OBS profile, and a broken profile means no OUTPUT_STARTED and every
// match aborting, so these are refused rather than clamped. They mirror the renderer's pickers.
var (
	allowedFPS     = []int{30, 60}
	allowedQuality = []string{"Stream", "HQ", "Lossless", "Small"}
	allowedFormat  = []string{"hybrid_mp4", "fragmented_mp4", "mkv", "mov"}
)

const (
	minClipPadding = 1
	maxClipPadding = 60
)

// audioSourceJSON is an audio source on the wire, where a blank target is null.
type audioSourceJSON struct {
	ID     string  `json:"id"`
	Kind   string  `json:"kind"`
	Target *string `json:"target"`
	Label  string  `json:"label"`
	Volume int     `json:"volume"`
	Muted  bool    `json:"muted"`
}

// settingsView is the read shape. The app-managed OBS connection is deliberately absent.
//
// AutoEncoderFallbackFrom is not a setting: with the encoder on Auto, it names the hardware encoder
// Auto picked and replaced with x264 for the rest of this process, because OBS couldn't start
// recording with it; null otherwise. The encoder still reads Auto, so the window says so beside it. It
// is never stored, and a save that sends it back has it ignored, as the patch has no such field.
type settingsView struct {
	Resolution         string                     `json:"resolution"`
	Encoder            string                     `json:"encoder"`
	RetentionCapGB     int                        `json:"retentionCapGb"`
	VideoDir           string                     `json:"videoDir"`
	AccountID          *int64                     `json:"accountId"`
	AudioSources       []audioSourceJSON          `json:"audioSources"`
	FPS                int                        `json:"fps"`
	Quality            string                     `json:"quality"`
	Format             string                     `json:"format"`
	StorageLocations   []settings.StorageLocation `json:"storageLocations"`
	AutoClipOnRampage  bool                       `json:"autoClipOnRampage"`
	ClipPaddingSeconds int                        `json:"clipPaddingSeconds"`
	RecordDemoMatches  bool                       `json:"recordDemoMatches"`
	RecordWatchedGames bool                       `json:"recordWatchedGames"`

	AutoEncoderFallbackFrom *string `json:"autoEncoderFallbackFrom"`
}

// settingsView is the read view of the current settings, with what Auto runs this process when the
// encoder is on Auto.
func (s *Server) settingsView(current *settings.Settings) settingsView {
	view := toSettingsView(current)
	if isAutoEncoder(current.Encoder) {
		view.AutoEncoderFallbackFrom = nullable(s.recorder.AutoEncoderFallbackFrom())
	}
	return view
}

// isAutoEncoder reports whether an encoder setting is Auto, which every blank spelling is.
func isAutoEncoder(encoder string) bool {
	return strings.TrimSpace(encoder) == ""
}

func toSettingsView(s *settings.Settings) settingsView {
	sources := make([]audioSourceJSON, 0, len(s.AudioSources))
	for _, source := range s.AudioSources {
		sources = append(sources, audioSourceJSON{
			ID:     source.ID,
			Kind:   source.Kind,
			Target: nullable(source.Target),
			Label:  source.Label,
			Volume: source.Volume,
			Muted:  source.Muted,
		})
	}
	locations := s.StorageLocations
	if locations == nil {
		locations = []settings.StorageLocation{}
	}
	return settingsView{
		Resolution:         s.Resolution,
		Encoder:            s.Encoder,
		RetentionCapGB:     s.RetentionCapGB,
		VideoDir:           s.VideoDir,
		AccountID:          s.AccountID,
		AudioSources:       sources,
		FPS:                s.FPS,
		Quality:            s.Quality,
		Format:             s.Format,
		StorageLocations:   locations,
		AutoClipOnRampage:  s.AutoClipOnRampage,
		ClipPaddingSeconds: s.ClipPaddingSeconds,
		RecordDemoMatches:  s.RecordDemoMatches,
		RecordWatchedGames: s.RecordWatchedGames,
	}
}

// settingsPatch is a partial update, where null or absent means leave it alone. The two lists are full
// replaces: null leaves the list, [] clears it. Clearing the account id needs its own flag, since a
// null id already means leave it.
type settingsPatch struct {
	Resolution         *string                    `json:"resolution"`
	Encoder            *string                    `json:"encoder"`
	RetentionCapGB     *int                       `json:"retentionCapGb"`
	VideoDir           *string                    `json:"videoDir"`
	AccountID          *int64                     `json:"accountId"`
	ClearAccountID     *bool                      `json:"clearAccountId"`
	AudioSources       []settings.AudioSource     `json:"audioSources"`
	FPS                *int                       `json:"fps"`
	Quality            *string                    `json:"quality"`
	Format             *string                    `json:"format"`
	StorageLocations   []settings.StorageLocation `json:"storageLocations"`
	AutoClipOnRampage  *bool                      `json:"autoClipOnRampage"`
	ClipPaddingSeconds *int                       `json:"clipPaddingSeconds"`
	RecordDemoMatches  *bool                      `json:"recordDemoMatches"`
	RecordWatchedGames *bool                      `json:"recordWatchedGames"`
}

func (s *Server) registerSettingsRoutes() {
	s.route("GET /settings", s.getSettings)
	s.route("PUT /settings", s.putSettings)
}

func (s *Server) getSettings(w http.ResponseWriter, _ *http.Request) error {
	return writeJSON(w, http.StatusOK, s.settingsView(s.settings.Get()))
}

func validateSimpleFields(patch *settingsPatch) error {
	if patch.FPS != nil && !slices.Contains(allowedFPS, *patch.FPS) {
		return badRequest("invalid fps: %d (allowed: %v)", *patch.FPS, allowedFPS)
	}
	if patch.Quality != nil && !slices.Contains(allowedQuality, *patch.Quality) {
		return badRequest("invalid quality: %s (allowed: %v)", *patch.Quality, allowedQuality)
	}
	if patch.Format != nil && !slices.Contains(allowedFormat, *patch.Format) {
		return badRequest("invalid format: %s (allowed: %v)", *patch.Format, allowedFormat)
	}
	// The renderer's Number() corrupts a pasted 64-bit SteamID into an imprecise float. A wrong id
	// would have the tagger key the player's own kills and deaths off someone else.
	clearing := patch.ClearAccountID != nil && *patch.ClearAccountID
	if !clearing && patch.AccountID != nil && !gsi.IsValidAccountID(*patch.AccountID) {
		return badRequest("invalid account id: %d (expected a 32-bit Dota account id)", *patch.AccountID)
	}
	for _, source := range patch.AudioSources {
		if !obs.IsAudioKind(source.Kind) {
			return badRequest("invalid audio source kind: %q", source.Kind)
		}
		if source.Volume < 0 || source.Volume > 100 {
			return badRequest("invalid audio source volume: %d (0..100)", source.Volume)
		}
	}
	// A cleared Max storage field arrives as 0, which would starve the sweeper's budget.
	if patch.RetentionCapGB != nil && *patch.RetentionCapGB <= 0 {
		return badRequest("retention cap must be > 0 GB (was %d)", *patch.RetentionCapGB)
	}
	// A huge number typed to mean unlimited is refused too, not stored: 0.1.x can't read it back, and
	// multiplied out to bytes it is what overflows a budget.
	if patch.RetentionCapGB != nil && *patch.RetentionCapGB > settings.MaxCapGB {
		return badRequest("retention cap must be at most %d GB (was %d)", settings.MaxCapGB, *patch.RetentionCapGB)
	}
	// A blank would survive until the next launch's backfill, with OBS, thumbnails and the archiver
	// each reading it differently in the meantime.
	if patch.VideoDir != nil && strings.TrimSpace(*patch.VideoDir) == "" {
		return badRequest("video directory must not be blank")
	}
	return nil
}

// putSettings applies a partial update. Storage paths are checked in two phases so the settings lock
// is never held across a filesystem touch, which on an unreachable network path can block for tens of
// seconds. The overlap rule and the probes run first against a snapshot. Inside the update only the
// overlap rule runs again, against the authoritative copy, so a concurrent save can't slip a nested
// pair in between.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) error {
	var patch settingsPatch
	if err := decodeBody(w, r, &patch); err != nil {
		return err
	}
	if err := validateSimpleFields(&patch); err != nil {
		return err
	}

	snapshot := s.settings.Get()
	if err := checkOverlap(&patch, snapshot); err != nil {
		return err
	}
	videoDir, err := prepareVideoDir(&patch, snapshot)
	if err != nil {
		return err
	}
	archives, err := prepareArchives(&patch, snapshot)
	if err != nil {
		return err
	}

	encoderChanged := false
	err = s.settings.Try(func(current *settings.Settings) error {
		if err := checkOverlap(&patch, current); err != nil {
			return err
		}
		// The window sends the encoder back on every save, so only a different one counts as a change.
		encoderChanged = patch.Encoder != nil && encoderSetting(*patch.Encoder) != encoderSetting(current.Encoder)
		applyPatch(current, &patch, videoDir, archives)
		return nil
	})
	if err != nil {
		return err
	}

	// An encoder the user picks applies as picked: Auto's swap to x264 for the rest of the process goes
	// with the change, so back on Auto the probed hardware encoder is tried again, as a restart of the
	// app would. Before the profile is rewritten below, so it names the encoder now in force.
	if encoderChanged {
		s.recorder.DropAutoEncoderFallback()
	}
	if s.obs != nil {
		// Best-effort, and it's a no-op while OBS is down: the saved settings are the truth, and the
		// next connect reconciles from them.
		s.obs.ReconcileAudioOnDemand()
		// Refreshes the profile for the next OBS launch. Unlike the audio this one has to surface: a
		// failure here leaves OBS recording with the old profile for the rest of the session.
		if err := s.obs.ApplyProfile(); err != nil {
			s.log.Error("bridge: could not rewrite the OBS profile after saving settings", "err", err)
			return serverError("settings saved but the OBS recording profile could not be updated")
		}
	}
	return writeJSON(w, http.StatusOK, s.settingsView(s.settings.Get()))
}

// encoderSetting is an encoder setting with every blank spelling of Auto as "".
func encoderSetting(encoder string) string {
	if isAutoEncoder(encoder) {
		return ""
	}
	return encoder
}

// checkOverlap applies the overlap rule to what the patch would leave in place. A videoDir-only patch
// still has to clear the archives already stored.
func checkOverlap(patch *settingsPatch, current *settings.Settings) error {
	if err := checkReadOnly(patch, current); err != nil {
		return err
	}
	if patch.StorageLocations != nil {
		activeDir := current.VideoDir
		if patch.VideoDir != nil {
			activeDir = *patch.VideoDir
		}
		return validateStorageLocations(patch.StorageLocations, activeDir)
	}
	if patch.VideoDir != nil {
		return validateStorageLocations(current.StorageLocations, *patch.VideoDir)
	}
	return nil
}

// checkReadOnly refuses to record or archive into a folder the app may only read from. Files written
// there would be ones it could never sweep, mixed in with a library that isn't its own.
func checkReadOnly(patch *settingsPatch, current *settings.Settings) error {
	if patch.VideoDir != nil && current.OverlapsReadOnly(*patch.VideoDir) {
		return badRequest("video directory overlaps a read-only folder imported from another library: %s", strings.TrimSpace(*patch.VideoDir))
	}
	for _, location := range patch.StorageLocations {
		if current.OverlapsReadOnly(location.Path) {
			return badRequest("storage location overlaps a read-only folder imported from another library: %s", location.Path)
		}
	}
	return nil
}

// validateStorageLocations rejects a blank path, a cap that isn't positive or is past MaxCapGB, and any
// two paths that are the same or nested. An archive on the active folder would move a file onto
// itself, and with a nested pair the bytes under the inner folder count toward both drives and the
// archiver keeps moving them. A cap larger than the drive isn't refused: the UI only warns about that.
func validateStorageLocations(locations []settings.StorageLocation, activeDir string) error {
	var accepted []string
	if strings.TrimSpace(activeDir) != "" {
		accepted = append(accepted, normalizeForCompare(activeDir))
	}
	for _, location := range locations {
		if strings.TrimSpace(location.Path) == "" {
			return badRequest("storage location path must not be blank")
		}
		if location.CapGB <= 0 {
			return badRequest("storage location cap must be > 0 GB (was %d for %s)", location.CapGB, location.Path)
		}
		if location.CapGB > settings.MaxCapGB {
			return badRequest("storage location cap must be at most %d GB (was %d for %s)", settings.MaxCapGB, location.CapGB, location.Path)
		}
		candidate := normalizeForCompare(location.Path)
		for _, existing := range accepted {
			if candidate == existing || containsDir(existing, candidate) || containsDir(candidate, existing) {
				return badRequest("storage location overlaps another folder (duplicate, nested, or the recording folder): %s", location.Path)
			}
		}
		accepted = append(accepted, candidate)
	}
	return nil
}

func normalizeForCompare(path string) string {
	return settings.NormalizePath(strings.TrimSpace(path))
}

func containsDir(outer, inner string) bool {
	return strings.HasPrefix(inner, settings.DirPrefix(outer))
}

// prepareVideoDir checks an incoming video folder. Only an unchanged folder skips the filesystem
// probe. Any other is about to be where OBS records, including one the user used to record to: a
// retained folder may have been deleted since, and an absent one fails StartRecord, so every match
// would go unrecorded without a word.
func prepareVideoDir(patch *settingsPatch, snapshot *settings.Settings) (*string, error) {
	if patch.VideoDir == nil {
		return nil, nil
	}
	known := map[string]struct{}{}
	addKnownPath(known, snapshot.VideoDir)
	dir, err := prepareStoragePath(*patch.VideoDir, "video directory", known)
	if err != nil {
		return nil, err
	}
	return &dir, nil
}

// prepareArchives checks an incoming archive list. The renderer re-sends the whole list on every save,
// and a drive already in use may be unplugged right now, which the sweeper and archiver tolerate, so a
// path keeping its role isn't probed and can't fail an unrelated save. A retired folder being added
// back is probed like a new one: the archiver can't heal a folder that has gone.
func prepareArchives(patch *settingsPatch, snapshot *settings.Settings) ([]settings.StorageLocation, error) {
	if patch.StorageLocations == nil {
		return nil, nil
	}
	known := map[string]struct{}{}
	addKnownPath(known, snapshot.VideoDir)
	for _, location := range snapshot.StorageLocations {
		addKnownPath(known, location.Path)
	}
	prepared := make([]settings.StorageLocation, 0, len(patch.StorageLocations))
	for _, location := range patch.StorageLocations {
		path, err := prepareStoragePath(location.Path, "storage location", known)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, settings.StorageLocation{ID: location.ID, Path: path, CapGB: location.CapGB})
	}
	return prepared, nil
}

func addKnownPath(known map[string]struct{}, path string) {
	if strings.TrimSpace(path) != "" {
		known[normalizeForCompare(path)] = struct{}{}
	}
}

func prepareStoragePath(raw, label string, skipProbe map[string]struct{}) (string, error) {
	trimmed, err := requireWellFormedDirectory(raw, label)
	if err != nil {
		return "", err
	}
	if _, skip := skipProbe[normalizeForCompare(trimmed)]; !skip {
		if err := probeUsableDirectory(trimmed, label); err != nil {
			return "", err
		}
	}
	return trimmed, nil
}

// requireWellFormedDirectory is the shape check, which touches no disk because it also runs for paths
// on a drive that may be offline. The path must be absolute: OBS runs in its own working directory, so
// a relative one would record to one folder and play back from another.
func requireWellFormedDirectory(raw, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", badRequest("%s must not be blank", label)
	}
	if !validWindowsPath(trimmed) {
		return "", badRequest("%s is not a valid path: %s", label, trimmed)
	}
	if !filepath.IsAbs(trimmed) {
		return "", badRequest("%s must be an absolute path (was: %s)", label, trimmed)
	}
	return trimmed, nil
}

// validWindowsPath refuses the characters Windows doesn't allow in a path, past the drive or share.
func validWindowsPath(path string) bool {
	return !strings.ContainsFunc(path[len(filepath.VolumeName(path)):], func(r rune) bool {
		return strings.ContainsRune(`<>:"|?*`, r) || unicode.IsControl(r)
	})
}

// probeUsableDirectory fails the save rather than the first recording. Creating the folder is
// deliberate and harmless, and the temp file is the only way to know it can be written to.
func probeUsableDirectory(dir, label string) error {
	if info, err := os.Stat(dir); err == nil && info.Mode().IsRegular() {
		return badRequest("%s points at an existing file, not a folder: %s", label, dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return badRequest("%s does not exist and could not be created: %s", label, dir)
	}
	probe, err := os.CreateTemp(dir, ".dotarec-write-probe*.tmp")
	if err != nil {
		return badRequest("%s is not writable: %s", label, dir)
	}
	probe.Close()
	os.Remove(probe.Name())
	return nil
}

func applyPatch(current *settings.Settings, patch *settingsPatch, videoDir *string, archives []settings.StorageLocation) {
	if patch.Resolution != nil {
		current.Resolution = *patch.Resolution
	}
	if patch.Encoder != nil {
		current.Encoder = *patch.Encoder
	}
	if patch.FPS != nil {
		current.FPS = *patch.FPS
	}
	if patch.Quality != nil {
		current.Quality = *patch.Quality
	}
	if patch.Format != nil {
		current.Format = *patch.Format
	}
	if patch.RetentionCapGB != nil {
		current.RetentionCapGB = *patch.RetentionCapGB
	}
	if videoDir != nil && *videoDir != current.VideoDir {
		// The new folder goes in first: the record helper compares against the current value.
		outgoing := current.VideoDir
		current.VideoDir = *videoDir
		settings.RecordPreviousVideoDir(current, outgoing)
	}
	if patch.ClearAccountID != nil && *patch.ClearAccountID {
		current.AccountID = nil
	} else if patch.AccountID != nil {
		account := *patch.AccountID
		current.AccountID = &account
	}
	if patch.AudioSources != nil {
		current.AudioSources = patch.AudioSources
	}
	if archives != nil {
		outgoing := current.StorageLocations
		current.StorageLocations = archives
		settings.RecordPreviousArchiveDirs(current, outgoing)
	} else if videoDir != nil {
		// A folder this patch landed the recordings on may have been a retained archive.
		settings.RecordPreviousArchiveDirs(current, nil)
	}
	if patch.AutoClipOnRampage != nil {
		current.AutoClipOnRampage = *patch.AutoClipOnRampage
	}
	if patch.ClipPaddingSeconds != nil {
		// Clamped rather than refused: odd padding only changes how long a clip is.
		current.ClipPaddingSeconds = min(maxClipPadding, max(minClipPadding, *patch.ClipPaddingSeconds))
	}
	if patch.RecordDemoMatches != nil {
		current.RecordDemoMatches = *patch.RecordDemoMatches
	}
	if patch.RecordWatchedGames != nil {
		current.RecordWatchedGames = *patch.RecordWatchedGames
	}
}
