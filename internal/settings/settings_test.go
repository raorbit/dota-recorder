package settings

import (
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const testVideoDir = `C:\videos`

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func load(t *testing.T, dir string) *Store {
	t.Helper()
	store, err := Load(dir, testVideoDir, quietLog())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return store
}

func update(t *testing.T, store *Store, mutate func(*Settings)) {
	t.Helper()
	if err := store.Update(mutate); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func byID(t *testing.T, store *Store, id string) AudioSource {
	t.Helper()
	for _, source := range store.Get().AudioSources {
		if source.ID == id {
			return source
		}
	}
	t.Fatalf("no audio source with id %q", id)
	return AudioSource{}
}

func writeSettings(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestFreshStoreHasBlankGSIAuthToken(t *testing.T) {
	if got := load(t, t.TempDir()).Get().GSIAuthToken; got != "" {
		t.Fatalf("token = %q", got)
	}
}

func TestGSIAuthTokenSurvivesUpdateAndReload(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) { s.GSIAuthToken = "tok-abc123" })

	if got := store.Get().GSIAuthToken; got != "tok-abc123" {
		t.Fatalf("in memory: %q", got)
	}
	if got := load(t, dir).Get().GSIAuthToken; got != "tok-abc123" {
		t.Fatalf("after reload: %q", got)
	}
}

func TestUnrelatedUpdateDoesNotWipeAPreviouslySetToken(t *testing.T) {
	store := load(t, t.TempDir())
	update(t, store, func(s *Settings) { s.GSIAuthToken = "keep-me" })
	update(t, store, func(s *Settings) { s.Resolution = "2560x1440" })

	got := store.Get()
	if got.GSIAuthToken != "keep-me" || got.Resolution != "2560x1440" {
		t.Fatalf("settings = %+v", got)
	}
}

func TestFreshStoreHasVideoControlDefaults(t *testing.T) {
	got := load(t, t.TempDir()).Get()
	if got.FPS != 30 || got.Quality != "Stream" || got.Format != "hybrid_mp4" {
		t.Fatalf("settings = %+v", got)
	}
}

func TestVideoControlsSurviveUpdateAndReload(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) {
		s.FPS = 60
		s.Quality = "HQ"
		s.Format = "mkv"
	})
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })

	for _, got := range []*Settings{store.Get(), load(t, dir).Get()} {
		if got.FPS != 60 || got.Quality != "HQ" || got.Format != "mkv" {
			t.Fatalf("settings = %+v", got)
		}
	}
}

func TestRecordDemoMatchesDefaultsOffAndSurvivesUpdateAndReload(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	if store.Get().RecordDemoMatches {
		t.Fatal("demo recording must default off")
	}
	update(t, store, func(s *Settings) { s.RecordDemoMatches = true })
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })

	if !store.Get().RecordDemoMatches || !load(t, dir).Get().RecordDemoMatches {
		t.Fatal("the setting was lost")
	}
}

func TestRecordWatchedGamesDefaultsOffAndSurvivesUpdateAndReload(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	if store.Get().RecordWatchedGames {
		t.Fatal("recording watched games must default off")
	}
	update(t, store, func(s *Settings) { s.RecordWatchedGames = true })
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
	if !store.Get().RecordWatchedGames || !load(t, dir).Get().RecordWatchedGames {
		t.Fatal("the setting was lost")
	}

	update(t, store, func(s *Settings) { s.RecordWatchedGames = false })
	if store.Get().RecordWatchedGames || load(t, dir).Get().RecordWatchedGames {
		t.Fatal("the setting came back on")
	}
}

func TestLoadBackfillsVideoControlsFromLegacyJSON(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"resolution":"1920x1080","fps":0,"quality":null}`)

	got := load(t, dir).Get()
	if got.FPS != 30 || got.Quality != "Stream" || got.Format != "hybrid_mp4" {
		t.Fatalf("settings = %+v", got)
	}
}

func TestLoadRestoresOBSConnectionDefaults(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"obsHost":"","obsPort":0}`)

	got := load(t, dir).Get()
	if got.OBSHost != "127.0.0.1" || got.OBSPort != ManagedOBSPort {
		t.Fatalf("settings = %+v", got)
	}
}

func TestBlankVideoDirFallsBackToTheDefault(t *testing.T) {
	if got := load(t, t.TempDir()).Get().VideoDir; got != testVideoDir {
		t.Fatalf("video dir = %q", got)
	}
}

func TestLoadBackfillsClipPadding(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"clipPaddingSeconds":0}`)

	if got := load(t, dir).Get().ClipPaddingSeconds; got != 8 {
		t.Fatalf("clip padding = %d", got)
	}
}

func TestFreshStoreSeedsDotaOnPlusTwoBuiltinRowsOff(t *testing.T) {
	store := load(t, t.TempDir())

	sources := store.Get().AudioSources
	if len(sources) != 3 {
		t.Fatalf("sources = %+v", sources)
	}
	game := sources[0]
	if game.Kind != "application" || game.Target != "::dota2.exe" || game.Volume != 100 || game.Muted || game.ID == "" {
		t.Fatalf("game = %+v", game)
	}
	if mic := byID(t, store, BuiltinMicrophoneID); mic.Kind != "input" || !mic.Muted {
		t.Fatalf("microphone must be present and off: %+v", mic)
	}
	if desktop := byID(t, store, BuiltinDesktopID); desktop.Kind != "output" || !desktop.Muted {
		t.Fatalf("desktop must be present and off: %+v", desktop)
	}
}

func TestLoadBackfillsBuiltinRowsForAnExistingListPreservingTheUsersApps(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"audioSources":[{"id":"dota-1","kind":"application","target":"::dota2.exe","label":"Dota 2","volume":100,"muted":false}]}`)

	store := load(t, dir)

	if got := len(store.Get().AudioSources); got != 3 {
		t.Fatalf("sources = %d", got)
	}
	if got := byID(t, store, "dota-1").Target; got != "::dota2.exe" {
		t.Fatalf("target = %q", got)
	}
	if !byID(t, store, BuiltinMicrophoneID).Muted || !byID(t, store, BuiltinDesktopID).Muted {
		t.Fatal("built-in rows must come back off")
	}
}

func TestLoadDoesNotDuplicateOrResetAnAlreadyPresentBuiltinRow(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"audioSources":[{"id":"`+BuiltinMicrophoneID+`","kind":"input","target":"default","label":"Microphone","volume":60,"muted":false}]}`)

	store := load(t, dir)

	mics := 0
	for _, source := range store.Get().AudioSources {
		if source.ID == BuiltinMicrophoneID {
			mics++
		}
	}
	if mics != 1 {
		t.Fatalf("microphone rows = %d", mics)
	}
	if mic := byID(t, store, BuiltinMicrophoneID); mic.Muted || mic.Volume != 60 {
		t.Fatalf("the user's mic state was reset: %+v", mic)
	}
	if !byID(t, store, BuiltinDesktopID).Muted {
		t.Fatal("desktop must be backfilled off")
	}
}

// An empty list is the user clearing every source. It stays cleared, apart from the built-in rows.
func TestAnExplicitlyEmptyAudioListIsNotReseeded(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{"audioSources":[]}`)

	sources := load(t, dir).Get().AudioSources
	if len(sources) != 2 {
		t.Fatalf("sources = %+v, want only the two built-in rows", sources)
	}
	for _, source := range sources {
		if source.Kind == "application" {
			t.Fatalf("the removed app capture came back: %+v", source)
		}
	}
}

func TestSaveLeavesNoTempFileAndParses(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
	update(t, store, func(s *Settings) { s.Resolution = "2560x1440" })

	if _, err := os.Stat(filepath.Join(dir, fileName+tmpSuffix)); !os.IsNotExist(err) {
		t.Fatalf("temp file: %v", err)
	}
	if got := load(t, dir).Get().Resolution; got != "2560x1440" {
		t.Fatalf("resolution = %q", got)
	}
}

func TestAShorterSaveLeavesNothingOfTheLongerFilesBefore(t *testing.T) {
	// Both files are written in place of what was there, and a tail left from a longer one would make
	// them unreadable.
	dir := t.TempDir()
	store := load(t, dir)
	long := strings.Repeat("x", 4096)
	update(t, store, func(s *Settings) { s.Resolution = long })
	update(t, store, func(s *Settings) { s.Resolution = long + "-again" })
	update(t, store, func(s *Settings) { s.Resolution = "short" })
	update(t, store, func(s *Settings) { s.Resolution = "shorter" })

	if backup := read(t, filepath.Join(dir, fileName+bakSuffix)); strings.Contains(backup, "xxxx") || !json.Valid([]byte(backup)) {
		t.Fatalf("backup = %.200s", backup)
	}
	if got := load(t, dir).Get().Resolution; got != "shorter" {
		t.Fatalf("resolution = %q", got)
	}
}

func TestSaveWritesOneDeepBackupOfThePreviousVersion(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) { s.Resolution = "AAA-version" })
	update(t, store, func(s *Settings) { s.Resolution = "BBB-version" })

	backup := read(t, filepath.Join(dir, fileName+bakSuffix))
	if !strings.Contains(backup, "AAA-version") || strings.Contains(backup, "BBB-version") {
		t.Fatalf("backup = %s", backup)
	}
	if got := load(t, dir).Get().Resolution; got != "BBB-version" {
		t.Fatalf("resolution = %q", got)
	}
}

func TestLoadRecoversFromBackupWhenPrimaryIsCorrupt(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	account := int64(96828122)
	update(t, store, func(s *Settings) {
		s.GSIAuthToken = "secret-token"
		s.AccountID = &account
	})
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
	writeSettings(t, dir, "{ this is not valid json")

	got := load(t, dir).Get()
	if got.GSIAuthToken != "secret-token" || got.AccountID == nil || *got.AccountID != account {
		t.Fatalf("settings = %+v", got)
	}
}

// The primary has to be healed at once: left corrupt, the next save would roll it over the good
// backup before the atomic move, and a crash in that window would lose both copies.
func TestBackupRecoveryRewritesThePrimarySoTheNextSaveCannotPoisonTheBackup(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) { s.GSIAuthToken = "secret-token" })
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
	writeSettings(t, dir, "{ this is not valid json")

	reloaded := load(t, dir)

	if got := reloaded.Get().GSIAuthToken; got != "secret-token" {
		t.Fatalf("token = %q", got)
	}
	if got := read(t, filepath.Join(dir, fileName)); !strings.Contains(got, "secret-token") {
		t.Fatalf("primary = %s", got)
	}
	if got := read(t, filepath.Join(dir, fileName+bakSuffix)); !strings.Contains(got, "secret-token") {
		t.Fatalf("backup = %s", got)
	}

	update(t, reloaded, func(s *Settings) { s.Resolution = "2560x1440" })
	backup := read(t, filepath.Join(dir, fileName+bakSuffix))
	if !strings.Contains(backup, "secret-token") || strings.Contains(backup, "not valid json") {
		t.Fatalf("backup = %s", backup)
	}
}

func TestCorruptPrimaryAndNoBackupFallsBackToDefaults(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, "{ nope")

	if got := load(t, dir).Get().Resolution; got != "1920x1080" {
		t.Fatalf("resolution = %q", got)
	}
}

func TestAudioSourcesSurviveAnUnrelatedUpdate(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) {
		s.AudioSources = []AudioSource{{ID: "a", Kind: "input", Target: "mic", Label: "Mic", Volume: 70, Muted: true}}
	})
	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })

	sources := store.Get().AudioSources
	if len(sources) != 1 || sources[0].ID != "a" || !sources[0].Muted {
		t.Fatalf("sources = %+v", sources)
	}

	reloaded := load(t, dir)
	if len(reloaded.Get().AudioSources) != 3 {
		t.Fatalf("sources = %+v", reloaded.Get().AudioSources)
	}
	if got := byID(t, reloaded, "a").Target; got != "mic" {
		t.Fatalf("target = %q", got)
	}
}

func TestFreshStoreHasEmptyHistoricalAndArchiveLists(t *testing.T) {
	got := load(t, t.TempDir()).Get()
	if got.PreviousVideoDirs == nil || got.PreviousArchiveDirs == nil || got.StorageLocations == nil {
		t.Fatalf("settings = %+v, want empty lists rather than nil", got)
	}
}

// What Get returns is shared with every reader, so an Update must not write through it.
func TestUpdateDoesNotMutateASnapshotAlreadyHandedOut(t *testing.T) {
	store := load(t, t.TempDir())
	before := store.Get()
	firstVolume := before.AudioSources[0].Volume

	update(t, store, func(s *Settings) {
		s.AudioSources[0].Volume = 1
		s.Resolution = "1x1"
	})

	if before.Resolution == "1x1" || before.AudioSources[0].Volume != firstVolume {
		t.Fatalf("the snapshot changed: %+v", before)
	}
}

func TestLoadWritesNothingUntilTheFirstUpdate(t *testing.T) {
	dir := t.TempDir()
	load(t, dir)

	if _, err := os.Stat(filepath.Join(dir, fileName)); !os.IsNotExist(err) {
		t.Fatalf("settings.json: %v", err)
	}
}

func TestReadOnlyFoldersSurviveASaveAndStartEmpty(t *testing.T) {
	dir := t.TempDir()
	store, err := Load(dir, `C:\videos`, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get().ReadOnlyDirs; len(got) != 0 {
		t.Fatalf("read-only folders = %#v on a fresh install, want none", got)
	}

	if err := store.Update(func(s *Settings) { s.ReadOnlyDirs = []string{`D:\old-library`} }); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir, `C:\videos`, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Get().ReadOnlyDirs; len(got) != 1 || got[0] != `D:\old-library` {
		t.Fatalf("read-only folders after a reload = %v", got)
	}
}

// legacyKeys are the keys 0.1.x declares: its SettingsStore.Settings fields, and the components of
// its AudioSource and StorageLocation records. Its plain ObjectMapper fails on any other key, and a
// settings.json it can't read has it start over from its defaults, so a rollback after cut-over must
// find nothing else in the file.
var legacyKeys = map[string][]string{
	"settings": {
		"resolution", "encoder", "fps", "quality", "format", "retentionCapGb", "storageLocations",
		"obsHost", "obsPort", "obsPassword", "videoDir", "previousVideoDirs", "previousArchiveDirs",
		"accountId", "opendotaApiKey", "gsiAuthToken", "audioSources", "autoClipOnRampage",
		"clipPaddingSeconds", "recordDemoMatches",
	},
	"audioSources":     {"id", "kind", "target", "label", "volume", "muted"},
	"storageLocations": {"id", "path", "capGb"},
}

func requireOnlyLegacyKeys(t *testing.T, what string, object map[string]json.RawMessage) {
	t.Helper()
	for key := range object {
		if !slices.Contains(legacyKeys[what], key) {
			t.Errorf("%s has %q, which 0.1.x doesn't declare and would refuse the whole file over", what, key)
		}
	}
}

func requireOnlyLegacyKeysInFile(t *testing.T, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if err := json.Unmarshal(content, &saved); err != nil {
		t.Fatal(err)
	}
	requireOnlyLegacyKeys(t, "settings", saved)
	for _, list := range []string{"audioSources", "storageLocations"} {
		var elements []map[string]json.RawMessage
		if err := json.Unmarshal(saved[list], &elements); err != nil {
			t.Fatalf("%s: %v", list, err)
		}
		if len(elements) == 0 {
			t.Fatalf("%s is empty, so its keys went unchecked", list)
		}
		for _, element := range elements {
			requireOnlyLegacyKeys(t, list, element)
		}
	}
}

func TestASavedFileHoldsOnlyKeysThatZeroOneXDeclares(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	// An archive, so its element keys are checked too.
	update(t, store, func(s *Settings) {
		s.StorageLocations = []StorageLocation{{ID: "a", Path: `D:\archive`, CapGB: 500}}
	})
	requireOnlyLegacyKeysInFile(t, filepath.Join(dir, fileName))

	// Clearing the read-only folders, as the cut-over does, leaves no key behind either.
	update(t, store, func(s *Settings) { s.ReadOnlyDirs = []string{`D:\old-library`} })
	update(t, store, func(s *Settings) { s.ReadOnlyDirs = []string{} })
	requireOnlyLegacyKeysInFile(t, filepath.Join(dir, fileName))

	// Nor does turning the recording of watched games on and off again.
	update(t, store, func(s *Settings) { s.RecordWatchedGames = true })
	update(t, store, func(s *Settings) { s.RecordWatchedGames = false })
	requireOnlyLegacyKeysInFile(t, filepath.Join(dir, fileName))
}

// sameJSON reports whether two JSON texts hold the same value, whatever their spacing and escapes.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var left, right any
	if err := json.Unmarshal([]byte(a), &left); err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	if err := json.Unmarshal([]byte(b), &right); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return reflect.DeepEqual(left, right)
}

// A settings.json can hold keys this build has no setting for: a newer version's, left by someone
// who went back to this one and may go on to that one again. 0.1.x writes such keys back and so does
// this app. Dropped, they were gone from the file at the first save.
func TestKeysThisBuildHasNoSettingForAreWrittenBack(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, fileName)
	unknown := map[string]string{
		"zoomOnKills":            `{"levels": [1, 2.5], "label": "a <b> & c"}`,
		"anotherVersionsSetting": `null`,
		"hotkey":                 `"Ctrl+Shift+R"`,
	}
	writeSettings(t, dir, `{
		"retentionCapGb": 400,
		"zoomOnKills": `+unknown["zoomOnKills"]+`,
		"gsiAuthToken": "tok-1",
		"anotherVersionsSetting": `+unknown["anotherVersionsSetting"]+`,
		"hotkey": `+unknown["hotkey"]+`
	}`)
	requireKept := func(when string) {
		t.Helper()
		var saved map[string]json.RawMessage
		if err := json.Unmarshal([]byte(read(t, file)), &saved); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		for name, want := range unknown {
			got, there := saved[name]
			if !there {
				t.Errorf("%s: %s is gone from the file", when, name)
			} else if !sameJSON(t, string(got), want) {
				t.Errorf("%s: %s = %s, want %s", when, name, got, want)
			}
		}
		if len(saved) != len(legacyKeys["settings"])+len(unknown) {
			t.Errorf("%s: the file holds %d keys, want the %d settings and these %d", when, len(saved), len(legacyKeys["settings"]), len(unknown))
		}
	}
	store := load(t, dir)

	update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
	requireKept("after a save")

	// The second save works from the copy the first one made of the settings.
	update(t, store, func(s *Settings) { s.RetentionCapGB = 300 })
	requireKept("after a second save")
	if got := store.Get(); got.RetentionCapGB != 300 || got.Resolution != "1280x720" || got.GSIAuthToken != "tok-1" {
		t.Errorf("the settings themselves are %+v", got)
	}

	// And the next start reads them from the file again.
	update(t, load(t, dir), func(s *Settings) { s.FPS = 60 })
	requireKept("after a restart and a save")

	// A file the app has to bring back from its backup has them too.
	if err := os.WriteFile(file, []byte("{ cut off"), 0o644); err != nil {
		t.Fatal(err)
	}
	load(t, dir)
	requireKept("after a recovery from the backup")
}

// With no such key in it, the file is written as it always was, byte for byte.
func TestAFileWithNoKeysOfAnotherVersionIsWrittenAsItAlwaysWas(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	update(t, store, func(s *Settings) {
		s.StorageLocations = []StorageLocation{{ID: "a", Path: `D:\archive <1> & 2`, CapGB: 500}}
		s.OpenDotaAPIKey = "key"
	})

	want, err := json.MarshalIndent(store.Get(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(dir, fileName)); got != string(want) {
		t.Errorf("the file holds\n%s\nwant\n%s", got, want)
	}
}

// capturedLog is a logger whose output the test reads back. It leaves out the time, whose digits
// could hold a value a test checks the log never shows.
func capturedLog() (*slog.Logger, *strings.Builder) {
	var out strings.Builder
	return slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{
		Level: slog.LevelWarn,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if len(groups) == 0 && attr.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attr
		},
	})), &out
}

// 0.1.x reads keys exactly. A hand edit can leave "retentionCapGB" beside the real "retentionCapGb",
// and encoding/json, which matches keys ignoring case, took whichever came last, or refused the whole
// file when that one held another type.
func TestAKeyThatOnlyDiffersFromASettingInCaseIsIgnored(t *testing.T) {
	cases := map[string]struct{ content, setting string }{
		"a number after the real key": {`{"retentionCapGb": 400, "retentionCapGB": 40, "gsiAuthToken": "tok-1"}`, "retentionCapGb"},
		"a quoted one after it":       {`{"retentionCapGb": 400, "retentionCapGB": "40", "gsiAuthToken": "tok-1"}`, "retentionCapGb"},
		"one before it":               {`{"RETENTIONCAPGB": 2000, "retentionCapGb": 400, "gsiAuthToken": "tok-1"}`, "retentionCapGb"},
		// Go folds the long s onto s, as Java's equalsIgnoreCase does.
		"a long s": {`{"retentionCapGb": 400, "gsiAuthToken": "tok-1", "gſiAuthToken": "tok-2000"}`, "gsiAuthToken"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeSettings(t, dir, c.content)
			logger, logged := capturedLog()

			store, err := Load(dir, testVideoDir, logger)

			if err != nil {
				t.Fatal(err)
			}
			if got := store.Get(); got.RetentionCapGB != 400 || got.GSIAuthToken != "tok-1" {
				t.Fatalf("cap = %d GB and token %q, want 0.1.x's 400 and the token", got.RetentionCapGB, got.GSIAuthToken)
			}
			if !strings.Contains(logged.String(), "level=WARN") || !strings.Contains(logged.String(), "setting="+c.setting) {
				t.Errorf("the ignored key wasn't logged: %s", logged)
			}
			// A time could hold 40 or 2000 itself.
			if strings.Contains(logged.String(), slog.TimeKey+"=") {
				t.Fatalf("the captured log has the time in it, so the value checks below could match it: %s", logged)
			}
			for _, value := range []string{"40", "2000", "tok-"} {
				if strings.Contains(logged.String(), value) {
					t.Errorf("the log holds the value %s: %s", value, logged)
				}
			}

			update(t, store, func(s *Settings) { s.Resolution = "1280x720" })
			var saved map[string]json.RawMessage
			if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, fileName))), &saved); err != nil {
				t.Fatal(err)
			}
			if string(saved["retentionCapGb"]) != "400" || len(saved) != len(legacyKeys["settings"]) {
				t.Errorf("saved = %v, want the declared keys alone, the cap at 400", saved)
			}
		})
	}
}

// 0.1.x's Jackson reads a whole number in quotes, or a number with a fraction, into a number field, so
// a hand edit that wrote either is the value 0.1.x uses, at the top and inside a list alike.
func TestNumbersAreReadAsJacksonReadsThem(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{
		"retentionCapGb": 400.0,
		"accountId": " 96828122 ",
		"clipPaddingSeconds": 1e1,
		"fps": 59.9,
		"storageLocations": [{"id": "a", "path": "D:/archive", "capGb": "500"}, {"id": "b", "path": "E:/more", "capGb": 3e2}],
		"audioSources": [{"id": "x", "kind": "application", "target": "::dota2.exe", "label": "Dota 2", "volume": "80"}]
	}`)
	writeBackup(t, dir, `{"retentionCapGb": 7}`)

	store := load(t, dir)

	got := store.Get()
	if got.RetentionCapGB != 400 || got.AccountID == nil || *got.AccountID != 96828122 || got.ClipPaddingSeconds != 10 || got.FPS != 59 {
		t.Errorf("cap %d GB, account %v, clip padding %d, fps %d, want 400, 96828122, 10 and 59 cut from 59.9",
			got.RetentionCapGB, got.AccountID, got.ClipPaddingSeconds, got.FPS)
	}
	want := []StorageLocation{{ID: "a", Path: "D:/archive", CapGB: 500}, {ID: "b", Path: "E:/more", CapGB: 300}}
	if !slices.Equal(got.StorageLocations, want) {
		t.Errorf("archive drives = %+v, want %+v", got.StorageLocations, want)
	}
	if source := byID(t, store, "x"); source.Volume != 80 {
		t.Errorf("volume = %d, want 80", source.Volume)
	}
}

// writeBackup leaves content as settings.json's backup.
func writeBackup(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, fileName+bakSuffix), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Inside an archive drive or an audio source, too, a key counts only under its exact name.
func TestAKeyInAListThatOnlyDiffersInCaseIsIgnored(t *testing.T) {
	dir := t.TempDir()
	writeSettings(t, dir, `{
		"storageLocations": [{"id": "a", "path": "D:/archive", "capGb": 500, "capGB": 40, "PATH": "C:/"}],
		"audioSources": [{"id": "x", "kind": "input", "volume": 80, "Volume": 5, "MUTED": true}]
	}`)
	logger, logged := capturedLog()

	store, err := Load(dir, testVideoDir, logger)

	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get().StorageLocations; len(got) != 1 || got[0].CapGB != 500 || got[0].Path != "D:/archive" {
		t.Errorf("archive drives = %+v, want 0.1.x's cap of 500 and its path", got)
	}
	if source := byID(t, store, "x"); source.Volume != 80 || source.Muted {
		t.Errorf("audio source = %+v, want volume 80 and not muted", source)
	}
	for _, key := range []string{"key=storageLocations[0].capGB", "key=storageLocations[0].PATH", "key=audioSources[0].Volume", "key=audioSources[0].MUTED"} {
		if !strings.Contains(logged.String(), key) {
			t.Errorf("%s wasn't logged: %s", key, logged)
		}
	}
}

// A value that doesn't fit its setting, even read as Jackson reads numbers, makes the file one 0.1.x
// can't read either. Dropping that setting alone could drop the archive drives, and then the sweeper
// deletes what it would have moved, so the app falls back to the backup as 0.1.x does, and to the
// defaults only when that is unreadable too. A key that only differs from a setting in case never
// makes a file unreadable: it is left out.
func TestAValueThatDoesntFitMakesTheFileUnreadable(t *testing.T) {
	cases := map[string]struct{ content, key string }{
		"a word for a number":         {`{"retentionCapGb": 400, "fps": "sixty"}`, "fps"},
		"a word in an archive drive":  {`{"retentionCapGb": 400, "storageLocations": [{"id": "a", "path": "D:/a", "capGb": "lots"}]}`, "storageLocations[0].capGb"},
		"an object for a list":        {`{"retentionCapGb": 400, "audioSources": {"id": "not a list"}}`, "audioSources"},
		"a quoted fraction":           {`{"retentionCapGb": "400.5"}`, "retentionCapGb"},
		"a list for a switch":         {`{"retentionCapGb": 400, "autoClipOnRampage": [true]}`, "autoClipOnRampage"},
		"a number too large to count": {`{"retentionCapGb": 1e40}`, "retentionCapGb"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for _, backup := range []bool{true, false} {
				dir := t.TempDir()
				writeSettings(t, dir, c.content)
				if backup {
					writeBackup(t, dir, `{"retentionCapGb": 300, "gsiAuthToken": "tok-1", "storageLocations": [{"id": "b", "path": "E:/b", "capGb": 90}]}`)
				}
				logger, logged := capturedLog()

				store, err := Load(dir, testVideoDir, logger)

				if err != nil {
					t.Fatal(err)
				}
				got := store.Get()
				switch {
				case backup && (got.RetentionCapGB != 300 || got.GSIAuthToken != "tok-1" || len(got.StorageLocations) != 1):
					t.Errorf("cap %d GB, token %q, archives %v, want the backup's", got.RetentionCapGB, got.GSIAuthToken, got.StorageLocations)
				case !backup && (got.RetentionCapGB != 50 || len(got.StorageLocations) != 0):
					t.Errorf("cap %d GB, archives %v, want the defaults with no backup to read", got.RetentionCapGB, got.StorageLocations)
				}
				if !strings.Contains(logged.String(), c.key+" doesn't fit") || strings.Contains(logged.String(), "sixty") ||
					strings.Contains(logged.String(), "lots") {
					t.Errorf("the log doesn't name %s, or holds its value: %s", c.key, logged)
				}
			}
		})
	}

	t.Run("a case variant with any value", func(t *testing.T) {
		dir := t.TempDir()
		writeSettings(t, dir, `{"retentionCapGb": 400, "retentionCapGB": {"not": "a number"}, "storageLocations": [{"capGb": 5, "CAPGB": "lots"}]}`)
		writeBackup(t, dir, `{"retentionCapGb": 300}`)

		got := load(t, dir).Get()

		if got.RetentionCapGB != 400 || len(got.StorageLocations) != 1 || got.StorageLocations[0].CapGB != 5 {
			t.Errorf("cap %d GB and archives %v, want the file's own", got.RetentionCapGB, got.StorageLocations)
		}
	})
}

func TestCapBytesSaturatesInsteadOfWrapping(t *testing.T) {
	const gib = int64(1024 * 1024 * 1024)
	cases := map[int]int64{
		-5:            0,
		0:             0,
		50:            50 * gib,
		MaxCapGB:      MaxCapGB * gib,
		8_589_934_591: 8_589_934_591 * gib, // the largest that fits
		8_589_934_592: math.MaxInt64,
		// What a user types to mean unlimited. Multiplied out it wraps to about -7.7e18.
		9_999_999_999: math.MaxInt64,
		math.MaxInt:   math.MaxInt64,
	}
	for capGB, want := range cases {
		if got := CapBytes(capGB); got != want {
			t.Errorf("CapBytes(%d) = %d, want %d", capGB, got, want)
		}
	}
}
