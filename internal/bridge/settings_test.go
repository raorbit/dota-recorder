package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// settingsBody is a PUT /settings body as the renderer sends it, keyed by the wire names.
type settingsBody map[string]any

// saveSettings sends a PUT that must succeed and returns the settings it answers with.
func (f *fixture) saveSettings(body settingsBody) settingsView {
	f.t.Helper()
	rec := f.do(http.MethodPut, "/settings", body)
	wantStatus(f.t, rec, http.StatusOK)
	return decode[settingsView](f.t, rec)
}

// refuseSettings sends a PUT that must be refused with a 400 and returns its message. A refused save
// must leave nothing behind: the store still holds the very same settings, and OBS was not touched.
func (f *fixture) refuseSettings(body settingsBody) string {
	f.t.Helper()
	before := f.config.Get()
	reconcilesBefore, appliesBefore := f.obs.calls()
	rec := f.do(http.MethodPut, "/settings", body)
	wantStatus(f.t, rec, http.StatusBadRequest)
	if f.config.Get() != before {
		f.t.Fatal("a refused save changed the stored settings")
	}
	if reconciles, applies := f.obs.calls(); reconciles != reconcilesBefore || applies != appliesBefore {
		f.t.Fatal("a refused save reached OBS")
	}
	return failureMessage(f.t, rec)
}

// offlineSettingsDir is an absolute path that can never exist or be created, because it sits under a
// regular file. It is the nearest a test gets to a stored path on an unplugged drive.
func offlineSettingsDir(t *testing.T) string {
	t.Helper()
	blocker := writeFile(t, filepath.Join(t.TempDir(), "unplugged-drive.bin"), nil)
	return filepath.Join(blocker, "offline-store")
}

func archiveSettings(path string, capGB int) []settings.StorageLocation {
	return []settings.StorageLocation{{ID: "a", Path: path, CapGB: capGB}}
}

func isSettingsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func TestTheSettingsShowOnlyTheUserFacingFields(t *testing.T) {
	f := newFixture(t)
	rec := f.get("/settings")
	wantStatus(t, rec, http.StatusOK)

	// The OBS connection is app-managed, and its password is a secret the window has no use for.
	fields := decode[map[string]json.RawMessage](t, rec)
	got := make([]string, 0, len(fields))
	for name := range fields {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{
		"accountId", "audioSources", "autoClipOnRampage", "autoEncoderFallbackFrom", "clipPaddingSeconds",
		"encoder", "format", "fps", "quality", "recordDemoMatches", "recordWatchedGames", "resolution",
		"retentionCapGb", "storageLocations", "videoDir",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
}

func TestASaveRoundTripsTheUserFacingFields(t *testing.T) {
	f := newFixture(t)
	clips := filepath.Join(t.TempDir(), "clips")

	view := f.saveSettings(settingsBody{
		"resolution": "1280x720", "encoder": "x264", "retentionCapGb": 80, "videoDir": clips, "accountId": 96828122,
	})

	if view.Resolution != "1280x720" || view.Encoder != "x264" || view.RetentionCapGB != 80 || view.VideoDir != clips {
		t.Fatalf("response = %+v", view)
	}
	if view.AccountID == nil || *view.AccountID != 96828122 {
		t.Fatalf("response account id = %v", view.AccountID)
	}
	// Persisted, not just echoed.
	stored := f.config.Get()
	if stored.Resolution != "1280x720" || stored.Encoder != "x264" || stored.RetentionCapGB != 80 || stored.VideoDir != clips {
		t.Fatalf("stored = %+v", stored)
	}
	if stored.AccountID == nil || *stored.AccountID != 96828122 {
		t.Fatalf("stored account id = %v", stored.AccountID)
	}
	if reconciles, applies := f.obs.calls(); reconciles != 1 || applies != 1 {
		t.Fatalf("OBS saw %d reconciles and %d profile writes, want one of each", reconciles, applies)
	}
}

func TestASaveRoundTripsTheVideoControls(t *testing.T) {
	f := newFixture(t)
	view := f.saveSettings(settingsBody{"fps": 60, "quality": "HQ", "format": "mkv"})

	if view.FPS != 60 || view.Quality != "HQ" || view.Format != "mkv" {
		t.Fatalf("response = %+v", view)
	}
	stored := f.config.Get()
	if stored.FPS != 60 || stored.Quality != "HQ" || stored.Format != "mkv" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestAProfileWriteFailureIsA500AfterTheSettingsAreSaved(t *testing.T) {
	// Swallowing it would leave OBS on a stale profile, and possibly never starting an output, for the
	// rest of the session. The settings are already saved, so a retry or the next launch picks them up.
	f := newFixture(t)
	f.obs.applyErr = errors.New("disk full")

	rec := f.do(http.MethodPut, "/settings", settingsBody{"resolution": "1280x720"})

	wantStatus(t, rec, http.StatusInternalServerError)
	if got := f.config.Get().Resolution; got != "1280x720" {
		t.Fatalf("stored resolution = %q, want the saved 1280x720", got)
	}
}

func TestABadSimpleFieldIsRefusedAndNothingIsSaved(t *testing.T) {
	cases := map[string]struct {
		body   settingsBody
		reason string
	}{
		// A garbage fps or format writes a profile OBS can't record with, so every match aborts.
		"fps":     {settingsBody{"fps": 144}, "fps"},
		"quality": {settingsBody{"quality": "garbage"}, "quality"},
		"format":  {settingsBody{"format": "avi"}, "format"},
		// A pasted 64-bit SteamID would key the player's own events off someone else.
		"steam id":        {settingsBody{"accountId": int64(76561198057093850)}, "account id"},
		"zero account id": {settingsBody{"accountId": 0}, "account id"},
		// A cleared Max storage field arrives as 0, which would starve the sweeper.
		"zero retention cap": {settingsBody{"retentionCapGb": 0}, "retention cap"},
		// A huge cap typed to mean unlimited is past what 0.1.x can read, and in bytes it can wrap a
		// budget negative.
		"huge retention cap": {settingsBody{"retentionCapGb": 9_999_999_999}, "retention cap"},
		// A blank folder would have OBS, thumbnails and the archiver each reading it differently.
		"blank video dir": {settingsBody{"videoDir": "   "}, "video directory"},
		// OBS runs in its own working directory, so a relative folder records to one place and plays
		// back from another.
		"relative video dir": {settingsBody{"videoDir": `relative\clips`}, "absolute"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if message := f.refuseSettings(c.body); !strings.Contains(message, c.reason) {
				t.Fatalf("message = %q, want it to mention %q", message, c.reason)
			}
		})
	}
}

func TestAnFPSOnlySaveLeavesTheOtherVideoControlsAlone(t *testing.T) {
	f := newFixture(t)
	f.config.Update(func(s *settings.Settings) {
		s.Quality = "Lossless"
		s.Format = "mov"
		s.Resolution = "2560x1440"
	})

	if view := f.saveSettings(settingsBody{"fps": 60}); view.FPS != 60 {
		t.Fatalf("fps = %d", view.FPS)
	}
	stored := f.config.Get()
	if stored.Quality != "Lossless" || stored.Format != "mov" || stored.Resolution != "2560x1440" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestASaveKeepsTheAppManagedOBSConnection(t *testing.T) {
	f := newFixture(t)
	f.config.Update(func(s *settings.Settings) {
		s.OBSPassword = "abc1234567890def"
		s.OBSPort = 4466
	})

	f.saveSettings(settingsBody{"resolution": "1280x720"})

	stored := f.config.Get()
	if stored.OBSPassword != "abc1234567890def" || stored.OBSPort != 4466 || stored.Resolution != "1280x720" {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestTheClearFlagRemovesTheAccountID(t *testing.T) {
	f := newFixture(t)
	f.config.Update(func(s *settings.Settings) { s.AccountID = ptr(int64(96828122)) })

	// A blanked Account ID field sends the flag and no id.
	view := f.saveSettings(settingsBody{"clearAccountId": true})

	if view.AccountID != nil || f.config.Get().AccountID != nil {
		t.Fatalf("account id survived: response %v, stored %v", view.AccountID, f.config.Get().AccountID)
	}
}

func TestANullAccountIDLeavesItAlone(t *testing.T) {
	f := newFixture(t)
	f.config.Update(func(s *settings.Settings) { s.AccountID = ptr(int64(96828122)) })

	f.saveSettings(settingsBody{"resolution": "1280x720", "accountId": nil})

	if got := f.config.Get().AccountID; got == nil || *got != 96828122 {
		t.Fatalf("account id = %v", got)
	}
}

func TestABadAudioSourceIsRefusedAndTheSeedSurvives(t *testing.T) {
	cases := map[string]settings.AudioSource{
		"unknown kind":    {ID: "x", Kind: "bogus", Target: "t", Label: "L", Volume: 100},
		"volume over 100": {ID: "x", Kind: "output", Target: "default", Label: "L", Volume: 150},
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.refuseSettings(settingsBody{"audioSources": []settings.AudioSource{source}})
			// Still the fresh-install seed of Dota and the two built-in rows.
			if got := len(f.config.Get().AudioSources); got != 3 {
				t.Fatalf("audio sources = %d, want the 3 seeded", got)
			}
		})
	}
}

func TestAFreshInstallSeedsDotaAudioAndTwoMutedBuiltInRows(t *testing.T) {
	// The game records out of the box, while neither the mic nor the desktop mix leaks in uninvited.
	f := newFixture(t)
	rec := f.get("/settings")
	wantStatus(t, rec, http.StatusOK)
	sources := decode[settingsView](t, rec).AudioSources

	if len(sources) != 3 {
		t.Fatalf("audio sources = %+v, want 3", sources)
	}
	game := slices.IndexFunc(sources, func(s audioSourceJSON) bool { return s.Kind == "application" })
	if game < 0 {
		t.Fatalf("no application source in %+v", sources)
	}
	if s := sources[game]; s.Target == nil || *s.Target != "::dota2.exe" || s.Volume != 100 || s.Muted {
		t.Fatalf("game source = %+v", s)
	}
	for _, id := range []string{settings.BuiltinMicrophoneID, settings.BuiltinDesktopID} {
		i := slices.IndexFunc(sources, func(s audioSourceJSON) bool { return s.ID == id })
		if i < 0 || !sources[i].Muted {
			t.Fatalf("built-in row %s missing or not muted: %+v", id, sources)
		}
	}
}

func TestAudioSourcesAreReplacedAsAWholeList(t *testing.T) {
	f := newFixture(t)
	view := f.saveSettings(settingsBody{"audioSources": []settings.AudioSource{
		{ID: "id-1", Kind: "output", Target: "default", Label: "Desktop", Volume: 100},
		{ID: "id-2", Kind: "application", Target: "::Discord.exe", Label: "Discord", Volume: 80, Muted: true},
	}})

	if len(view.AudioSources) != 2 {
		t.Fatalf("response sources = %+v", view.AudioSources)
	}
	stored := f.config.Get().AudioSources
	if len(stored) != 2 || stored[1].Target != "::Discord.exe" || !stored[1].Muted {
		t.Fatalf("stored sources = %+v", stored)
	}
}

func TestANullAudioSourceListLeavesItAlone(t *testing.T) {
	f := newFixture(t)
	f.saveSettings(settingsBody{"audioSources": []settings.AudioSource{{ID: "id-1", Kind: "input", Target: "mic", Label: "Mic", Volume: 50}}})

	f.saveSettings(settingsBody{"resolution": "1280x720", "audioSources": nil})

	if stored := f.config.Get().AudioSources; len(stored) != 1 || stored[0].ID != "id-1" {
		t.Fatalf("stored sources = %+v", stored)
	}
}

func TestAnEmptyAudioSourceListClearsIt(t *testing.T) {
	// Distinct from null, which leaves the list alone.
	f := newFixture(t)
	view := f.saveSettings(settingsBody{"audioSources": []settings.AudioSource{}})

	if len(view.AudioSources) != 0 || len(f.config.Get().AudioSources) != 0 {
		t.Fatalf("sources survived: response %+v, stored %+v", view.AudioSources, f.config.Get().AudioSources)
	}
}

func TestAFreshInstallHasNoArchiveDrives(t *testing.T) {
	f := newFixture(t)
	rec := f.get("/settings")
	wantStatus(t, rec, http.StatusOK)
	if got := decode[settingsView](t, rec).StorageLocations; got == nil || len(got) != 0 {
		t.Fatalf("storage locations = %v, want an empty list", got)
	}
}

func TestArchiveDrivesAreReplacedAsAWholeList(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	archiveA, archiveB := filepath.Join(root, "dota-archive-a"), filepath.Join(root, "dota-archive-b")

	view := f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{
		{ID: "a", Path: archiveA, CapGB: 2000},
		{ID: "b", Path: archiveB, CapGB: 4000},
	}})

	if len(view.StorageLocations) != 2 {
		t.Fatalf("response locations = %+v", view.StorageLocations)
	}
	stored := f.config.Get().StorageLocations
	if len(stored) != 2 || stored[1].Path != archiveB || stored[1].CapGB != 4000 {
		t.Fatalf("stored locations = %+v", stored)
	}
}

func TestANullArchiveListLeavesItAlone(t *testing.T) {
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})

	f.saveSettings(settingsBody{"resolution": "1280x720", "storageLocations": nil})

	if stored := f.config.Get().StorageLocations; len(stored) != 1 || stored[0].Path != archive {
		t.Fatalf("stored locations = %+v", stored)
	}
}

func TestAnEmptyArchiveListClearsIt(t *testing.T) {
	f := newFixture(t)
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(filepath.Join(t.TempDir(), "archive"), 500)})

	view := f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})

	if len(view.StorageLocations) != 0 || len(f.config.Get().StorageLocations) != 0 {
		t.Fatalf("locations survived: response %+v, stored %+v", view.StorageLocations, f.config.Get().StorageLocations)
	}
}

func TestABadArchiveListIsRefusedBeforeAnyFolderIsCreated(t *testing.T) {
	// These are pure rules, checked before the probes, so none of the paths may appear on disk.
	cases := map[string]struct {
		videoDir  string
		locations func(at func(string) string) []settings.StorageLocation
	}{
		"blank path": {"", func(func(string) string) []settings.StorageLocation { return archiveSettings("  ", 500) }},
		"zero cap": {"", func(at func(string) string) []settings.StorageLocation {
			return archiveSettings(at("archive"), 0)
		}},
		"huge cap": {"", func(at func(string) string) []settings.StorageLocation {
			return archiveSettings(at("archive"), settings.MaxCapGB+1)
		}},
		"relative path": {"", func(func(string) string) []settings.StorageLocation {
			return archiveSettings(`relative\archive`, 500)
		}},
		"duplicate paths": {"", func(at func(string) string) []settings.StorageLocation {
			return []settings.StorageLocation{{ID: "a", Path: at("archive"), CapGB: 500}, {ID: "b", Path: at("archive"), CapGB: 800}}
		}},
		// An archive on the recording folder would move a file onto itself.
		"the recording folder": {"clips", func(at func(string) string) []settings.StorageLocation {
			return archiveSettings(at("clips"), 500)
		}},
		// With a nested pair the inner folder's bytes count toward both, and the archiver keeps moving
		// them.
		"inside the recording folder": {"rec", func(at func(string) string) []settings.StorageLocation {
			return archiveSettings(at(`rec\archive`), 500)
		}},
		"inside another archive": {"clips", func(at func(string) string) []settings.StorageLocation {
			return []settings.StorageLocation{{ID: "a", Path: at("archive"), CapGB: 500}, {ID: "b", Path: at(`archive\inner`), CapGB: 800}}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			root := t.TempDir()
			at := func(name string) string { return filepath.Join(root, name) }
			body := settingsBody{"storageLocations": c.locations(at)}
			if c.videoDir != "" {
				body["videoDir"] = at(c.videoDir)
			}

			f.refuseSettings(body)

			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("a refused save created %v", entries)
			}
			if got := f.config.Get().StorageLocations; len(got) != 0 {
				t.Fatalf("locations = %+v", got)
			}
		})
	}
}

func TestARelativeArchiveIsComparedAfterItIsMadeAbsolute(t *testing.T) {
	// "." has to be resolved before the overlap rule, or it slips past and lands on the recording
	// folder at move time.
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.refuseSettings(settingsBody{"videoDir": wd, "storageLocations": archiveSettings(".", 500)})
}

func TestMovingTheVideoFolderRetainsTheOldOne(t *testing.T) {
	// Recordings under the old folder keep absolute paths there and must stay playable and deletable.
	f := newFixture(t)
	root := t.TempDir()
	clipsOld, clipsNew := filepath.Join(root, "clips-old"), filepath.Join(root, "clips-new")
	f.saveSettings(settingsBody{"videoDir": clipsOld})

	f.saveSettings(settingsBody{"videoDir": clipsNew})

	stored := f.config.Get()
	if stored.VideoDir != clipsNew || !slices.Contains(stored.PreviousVideoDirs, clipsOld) {
		t.Fatalf("video dir = %q, previous = %v", stored.VideoDir, stored.PreviousVideoDirs)
	}
}

func TestResendingTheSameVideoFolderRetainsNothing(t *testing.T) {
	f := newFixture(t)
	f.saveSettings(settingsBody{"videoDir": f.videoDir})

	stored := f.config.Get()
	if stored.VideoDir != f.videoDir || len(stored.PreviousVideoDirs) != 0 {
		t.Fatalf("video dir = %q, previous = %v", stored.VideoDir, stored.PreviousVideoDirs)
	}
}

func TestAVideoFolderOnlySaveIsCheckedAgainstTheStoredArchives(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	clips, archive := filepath.Join(root, "clips"), filepath.Join(root, "archive")
	f.saveSettings(settingsBody{"videoDir": clips, "storageLocations": archiveSettings(archive, 500)})

	inner := filepath.Join(archive, "inner")
	f.refuseSettings(settingsBody{"videoDir": inner})

	if f.config.Get().VideoDir != clips || fileExists(inner) {
		t.Fatalf("video dir = %q, nested folder created = %v", f.config.Get().VideoDir, fileExists(inner))
	}
}

func TestAVideoFolderOnlySaveApartFromTheStoredArchivesIsAccepted(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	f.saveSettings(settingsBody{"videoDir": filepath.Join(root, "clips"), "storageLocations": archiveSettings(filepath.Join(root, "archive"), 500)})

	newClips := filepath.Join(root, "new-clips")
	view := f.saveSettings(settingsBody{"videoDir": newClips})

	if view.VideoDir != newClips || len(f.config.Get().StorageLocations) != 1 {
		t.Fatalf("video dir = %q, locations = %+v", view.VideoDir, f.config.Get().StorageLocations)
	}
}

func TestASaveRoundTripsTheClipFields(t *testing.T) {
	f := newFixture(t)
	view := f.saveSettings(settingsBody{"autoClipOnRampage": true, "clipPaddingSeconds": 12})
	if !view.AutoClipOnRampage || view.ClipPaddingSeconds != 12 {
		t.Fatalf("response = %+v", view)
	}
	if stored := f.config.Get(); !stored.AutoClipOnRampage || stored.ClipPaddingSeconds != 12 {
		t.Fatalf("stored = %+v", stored)
	}

	view = f.saveSettings(settingsBody{"autoClipOnRampage": false, "clipPaddingSeconds": 45})
	if view.AutoClipOnRampage || view.ClipPaddingSeconds != 45 {
		t.Fatalf("response = %+v", view)
	}
	if stored := f.config.Get(); stored.AutoClipOnRampage || stored.ClipPaddingSeconds != 45 {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestASaveRoundTripsRecordDemoMatches(t *testing.T) {
	f := newFixture(t)
	// Off on a fresh install: Hero Demo sessions are skipped until opted in.
	rec := f.get("/settings")
	wantStatus(t, rec, http.StatusOK)
	if decode[settingsView](t, rec).RecordDemoMatches {
		t.Fatal("a fresh install records demo matches")
	}

	if view := f.saveSettings(settingsBody{"recordDemoMatches": true}); !view.RecordDemoMatches {
		t.Fatal("response did not turn it on")
	}
	if !f.config.Get().RecordDemoMatches {
		t.Fatal("not stored")
	}

	f.saveSettings(settingsBody{"resolution": "1280x720"})
	if !f.config.Get().RecordDemoMatches {
		t.Fatal("a save without the field turned it off")
	}

	if view := f.saveSettings(settingsBody{"recordDemoMatches": false}); view.RecordDemoMatches {
		t.Fatal("response did not turn it off")
	}
	if f.config.Get().RecordDemoMatches {
		t.Fatal("still stored as on")
	}
}

func TestASaveRoundTripsRecordWatchedGames(t *testing.T) {
	f := newFixture(t)
	// Off on a fresh install: a replay is not a match of the user's.
	rec := f.get("/settings")
	wantStatus(t, rec, http.StatusOK)
	if decode[settingsView](t, rec).RecordWatchedGames {
		t.Fatal("a fresh install records watched games")
	}

	if view := f.saveSettings(settingsBody{"recordWatchedGames": true}); !view.RecordWatchedGames {
		t.Fatal("response did not turn it on")
	}
	f.saveSettings(settingsBody{"resolution": "1280x720"})
	if !f.config.Get().RecordWatchedGames {
		t.Fatal("not stored, or a save without the field turned it off")
	}

	if view := f.saveSettings(settingsBody{"recordWatchedGames": false}); view.RecordWatchedGames {
		t.Fatal("response did not turn it off")
	}
	if f.config.Get().RecordWatchedGames {
		t.Fatal("still stored as on")
	}
}

func TestClipPaddingOutOfRangeIsClamped(t *testing.T) {
	// Clamped rather than refused: odd padding only changes how long a clip is. A cleared field arrives
	// as 0.
	cases := map[string]struct{ sent, want int }{
		"below": {0, 1},
		"above": {100, 60},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			view := f.saveSettings(settingsBody{"clipPaddingSeconds": c.sent})
			if view.ClipPaddingSeconds != c.want || f.config.Get().ClipPaddingSeconds != c.want {
				t.Fatalf("padding = %d (stored %d), want %d", view.ClipPaddingSeconds, f.config.Get().ClipPaddingSeconds, c.want)
			}
		})
	}
}

func TestDistinctArchivesWithPositiveCapsAreAccepted(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	archiveOne := filepath.Join(root, "archive-one")

	view := f.saveSettings(settingsBody{
		"retentionCapGb": 80,
		"videoDir":       filepath.Join(root, "clips"),
		"storageLocations": []settings.StorageLocation{
			{ID: "a", Path: archiveOne, CapGB: 2000},
			{ID: "b", Path: filepath.Join(root, "archive-two"), CapGB: 4000},
		},
	})

	if view.RetentionCapGB != 80 || len(view.StorageLocations) != 2 {
		t.Fatalf("response = %+v", view)
	}
	stored := f.config.Get()
	if stored.RetentionCapGB != 80 || len(stored.StorageLocations) != 2 ||
		stored.StorageLocations[0].Path != archiveOne || stored.StorageLocations[1].CapGB != 4000 {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestTheLargestCapsAreAccepted(t *testing.T) {
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")

	view := f.saveSettings(settingsBody{
		"retentionCapGb":   settings.MaxCapGB,
		"storageLocations": archiveSettings(archive, settings.MaxCapGB),
	})

	if view.RetentionCapGB != settings.MaxCapGB || len(view.StorageLocations) != 1 || view.StorageLocations[0].CapGB != settings.MaxCapGB {
		t.Fatalf("response = %+v", view)
	}
}

func TestAStoragePathOnAnExistingFileIsRefusedAndTheFileSurvives(t *testing.T) {
	cases := map[string]func(file string) settingsBody{
		"video folder": func(file string) settingsBody { return settingsBody{"videoDir": file} },
		"archive": func(file string) settingsBody {
			return settingsBody{"storageLocations": archiveSettings(file, 500)}
		},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			file := writeFile(t, filepath.Join(t.TempDir(), "not-a-folder.mp4"), testBytes(10))

			f.refuseSettings(body(file))

			if info, err := os.Stat(file); err != nil || !info.Mode().IsRegular() {
				t.Fatalf("the file did not survive: %v", err)
			}
		})
	}
}

func TestAVideoFolderThatCannotBeCreatedIsRefusedAtSaveTime(t *testing.T) {
	// Failing here is a visible error; failing at the first recording is a match silently lost.
	f := newFixture(t)
	f.refuseSettings(settingsBody{"videoDir": offlineSettingsDir(t)})
}

func TestStoragePathsAreTrimmedBeforeTheyAreStored(t *testing.T) {
	// So the stored path, OBS's output folder and the overlap rule all agree on one string.
	f := newFixture(t)
	root := t.TempDir()
	clips, archive := filepath.Join(root, "clips"), filepath.Join(root, "archive")

	f.saveSettings(settingsBody{"videoDir": "  " + clips + "  ", "storageLocations": archiveSettings(" "+archive+" ", 500)})

	stored := f.config.Get()
	if stored.VideoDir != clips || stored.StorageLocations[0].Path != archive {
		t.Fatalf("video dir = %q, archive = %q", stored.VideoDir, stored.StorageLocations[0].Path)
	}
}

func TestAMissingVideoFolderIsCreatedAtSaveTime(t *testing.T) {
	// So OBS's first write never meets a missing folder.
	f := newFixture(t)
	clips := filepath.Join(t.TempDir(), "brand-new-clips")

	f.saveSettings(settingsBody{"videoDir": clips})

	if f.config.Get().VideoDir != clips || !isSettingsDir(clips) {
		t.Fatalf("video dir = %q, created = %v", f.config.Get().VideoDir, isSettingsDir(clips))
	}
}

func TestARemovedArchiveStaysAStorageRoot(t *testing.T) {
	// Recordings the archiver moved there keep absolute paths under it.
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})

	f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})

	stored := f.config.Get()
	if !slices.Equal(stored.PreviousArchiveDirs, []string{archive}) {
		t.Fatalf("previous archives = %v", stored.PreviousArchiveDirs)
	}
	if !settings.IsUnder(filepath.Join(archive, "match-42.mp4"), stored.Roots()) {
		t.Fatalf("a recording in the removed archive is outside the roots %v", stored.Roots())
	}
}

func TestEditingAnArchivePathRetainsTheOldPath(t *testing.T) {
	f := newFixture(t)
	root := t.TempDir()
	oldArchive, newArchive := filepath.Join(root, "archive-old"), filepath.Join(root, "archive-new")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(oldArchive, 500)})

	f.saveSettings(settingsBody{"storageLocations": archiveSettings(newArchive, 500)})

	stored := f.config.Get()
	if len(stored.StorageLocations) != 1 || stored.StorageLocations[0].Path != newArchive {
		t.Fatalf("locations = %+v", stored.StorageLocations)
	}
	if !slices.Equal(stored.PreviousArchiveDirs, []string{oldArchive}) {
		t.Fatalf("previous archives = %v", stored.PreviousArchiveDirs)
	}
}

func TestReaddingARetiredArchiveDropsItAndRemovingItAgainRetainsItOnce(t *testing.T) {
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	add := settingsBody{"storageLocations": archiveSettings(archive, 500)}
	clear := settingsBody{"storageLocations": []settings.StorageLocation{}}

	f.saveSettings(add)
	f.saveSettings(clear)
	f.saveSettings(add)
	if got := f.config.Get().PreviousArchiveDirs; len(got) != 0 {
		t.Fatalf("previous archives after the re-add = %v", got)
	}

	f.saveSettings(clear)
	if got := f.config.Get().PreviousArchiveDirs; !slices.Equal(got, []string{archive}) {
		t.Fatalf("previous archives after removing it again = %v", got)
	}
}

func TestAVideoFolderLandingOnARetiredArchiveDropsIt(t *testing.T) {
	// The save omits the archive list, yet the folder is an active root again.
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})
	f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})
	if got := f.config.Get().PreviousArchiveDirs; !slices.Equal(got, []string{archive}) {
		t.Fatalf("previous archives = %v", got)
	}

	f.saveSettings(settingsBody{"videoDir": archive})

	stored := f.config.Get()
	if stored.VideoDir != archive || len(stored.PreviousArchiveDirs) != 0 {
		t.Fatalf("video dir = %q, previous archives = %v", stored.VideoDir, stored.PreviousArchiveDirs)
	}
}

func TestARetiredParentSurvivesAVideoFolderInsideIt(t *testing.T) {
	// The new folder covers only its own subtree, not the files directly under the parent, which would
	// otherwise be stranded outside every root.
	f := newFixture(t)
	parent := filepath.Join(t.TempDir(), "parent-archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(parent, 500)})
	f.saveSettings(settingsBody{"storageLocations": []settings.StorageLocation{}})

	nested := filepath.Join(parent, "recordings")
	f.saveSettings(settingsBody{"videoDir": nested})

	stored := f.config.Get()
	if stored.VideoDir != nested || !slices.Equal(stored.PreviousArchiveDirs, []string{parent}) {
		t.Fatalf("video dir = %q, previous archives = %v", stored.VideoDir, stored.PreviousArchiveDirs)
	}
	if !settings.IsUnder(filepath.Join(parent, "stranded-match.mp4"), stored.Roots()) {
		t.Fatalf("a recording directly under the parent is outside the roots %v", stored.Roots())
	}
}

func TestARetiredArchiveIsRetainedOnceWhateverItsCase(t *testing.T) {
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	clear := settingsBody{"storageLocations": []settings.StorageLocation{}}

	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})
	f.saveSettings(clear)
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(strings.ToUpper(archive), 500)})
	f.saveSettings(clear)

	if got := f.config.Get().PreviousArchiveDirs; len(got) != 1 {
		t.Fatalf("previous archives = %v, want one entry", got)
	}
}

func TestResendingAStoredOfflineArchiveDoesNotFailAnUnrelatedSave(t *testing.T) {
	// The renderer re-sends the whole list on every save, and an unplugged archive drive is a state the
	// sweeper and archiver tolerate, so it must not fail an fps change.
	f := newFixture(t)
	offline := offlineSettingsDir(t)
	f.config.Update(func(s *settings.Settings) { s.StorageLocations = archiveSettings(offline, 500) })

	view := f.saveSettings(settingsBody{"videoDir": f.videoDir, "fps": 60, "storageLocations": archiveSettings(offline, 500)})

	if view.FPS != 60 || f.config.Get().FPS != 60 {
		t.Fatalf("fps = %d (stored %d)", view.FPS, f.config.Get().FPS)
	}
	if stored := f.config.Get().StorageLocations; len(stored) != 1 || stored[0].Path != offline {
		t.Fatalf("locations = %+v", stored)
	}
}

func TestAVideoFolderMoveSucceedsWhileAStoredArchiveIsOffline(t *testing.T) {
	// An emergency move off a full recording drive has to work with an archive drive unplugged: only
	// the new folder is probed.
	f := newFixture(t)
	offline := offlineSettingsDir(t)
	root := t.TempDir()
	clipsOld, clipsNew := filepath.Join(root, "clips-old"), filepath.Join(root, "clips-new")
	f.config.Update(func(s *settings.Settings) {
		s.VideoDir = clipsOld
		s.StorageLocations = archiveSettings(offline, 500)
	})

	view := f.saveSettings(settingsBody{"videoDir": clipsNew, "storageLocations": archiveSettings(offline, 500)})

	stored := f.config.Get()
	if view.VideoDir != clipsNew || !isSettingsDir(clipsNew) {
		t.Fatalf("video dir = %q, created = %v", view.VideoDir, isSettingsDir(clipsNew))
	}
	if !slices.Contains(stored.PreviousVideoDirs, clipsOld) || stored.StorageLocations[0].Path != offline {
		t.Fatalf("previous = %v, locations = %+v", stored.PreviousVideoDirs, stored.StorageLocations)
	}
}

func TestResendingAStoredOfflineVideoFolderIsNotProbed(t *testing.T) {
	f := newFixture(t)
	offline := offlineSettingsDir(t)
	f.config.Update(func(s *settings.Settings) { s.VideoDir = offline })

	view := f.saveSettings(settingsBody{"videoDir": offline, "fps": 60})

	stored := f.config.Get()
	if view.FPS != 60 || stored.VideoDir != offline {
		t.Fatalf("fps = %d, video dir = %q", view.FPS, stored.VideoDir)
	}
	// Not a move, so nothing is retained.
	if len(stored.PreviousVideoDirs) != 0 {
		t.Fatalf("previous = %v", stored.PreviousVideoDirs)
	}
}

func TestMovingBackToARetiredVideoFolderThatIsGoneRecreatesIt(t *testing.T) {
	// A changed folder is probed even when it is a historical root. Skipped, a folder deleted since
	// would be saved, StartRecord would fail on it, and every match would go unrecorded without a word.
	f := newFixture(t)
	root := t.TempDir()
	clips, retired := filepath.Join(root, "clips"), filepath.Join(root, "retired-vods")
	f.config.Update(func(s *settings.Settings) {
		s.VideoDir = clips
		s.PreviousVideoDirs = append(s.PreviousVideoDirs, retired)
	})

	view := f.saveSettings(settingsBody{"videoDir": retired})

	if view.VideoDir != retired || !isSettingsDir(retired) {
		t.Fatalf("video dir = %q, created = %v", view.VideoDir, isSettingsDir(retired))
	}
	if !slices.Contains(f.config.Get().PreviousVideoDirs, clips) {
		t.Fatalf("previous = %v, want the outgoing %s", f.config.Get().PreviousVideoDirs, clips)
	}
}

func TestMovingToARetiredVideoFolderOnAnOfflineDriveIsRefused(t *testing.T) {
	f := newFixture(t)
	offline := offlineSettingsDir(t)
	f.config.Update(func(s *settings.Settings) { s.PreviousVideoDirs = append(s.PreviousVideoDirs, offline) })

	f.refuseSettings(settingsBody{"videoDir": offline})
}

func TestEditingAnArchiveToAnUnusablePathIsStillProbed(t *testing.T) {
	// Only a path keeping its role skips the probe.
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	f.saveSettings(settingsBody{"storageLocations": archiveSettings(archive, 500)})

	f.refuseSettings(settingsBody{"storageLocations": archiveSettings(offlineSettingsDir(t), 500)})
}

func TestReaddingARetiredArchiveOnAnOfflineDriveIsRefused(t *testing.T) {
	// History proves the folder existed once, not that it still does, and the archiver can't heal a
	// target that has gone, so it would silently never receive a file.
	f := newFixture(t)
	offline := offlineSettingsDir(t)
	f.config.Update(func(s *settings.Settings) { s.PreviousArchiveDirs = append(s.PreviousArchiveDirs, offline) })

	f.refuseSettings(settingsBody{"storageLocations": archiveSettings(offline, 500)})
}

func TestReaddingARetiredArchiveThatIsGoneRecreatesIt(t *testing.T) {
	f := newFixture(t)
	retired := filepath.Join(t.TempDir(), "retired-archive")
	f.config.Update(func(s *settings.Settings) { s.PreviousArchiveDirs = append(s.PreviousArchiveDirs, retired) })

	view := f.saveSettings(settingsBody{"storageLocations": archiveSettings(retired, 500)})

	if len(view.StorageLocations) != 1 || !isSettingsDir(retired) {
		t.Fatalf("locations = %+v, created = %v", view.StorageLocations, isSettingsDir(retired))
	}
	// Active again, so it leaves the historical list.
	if got := f.config.Get().PreviousArchiveDirs; len(got) != 0 {
		t.Fatalf("previous archives = %v", got)
	}
}

// interleavedSettingsStore runs before ahead of the first update, so a test can see what the disk
// looks like when the update begins, or land another save between the snapshot checks and the update.
type interleavedSettingsStore struct {
	*settings.Store
	before func()
	ran    bool
}

func (s *interleavedSettingsStore) Try(mutate func(*settings.Settings) error) error {
	if !s.ran {
		s.ran = true
		s.before()
	}
	return s.Store.Try(mutate)
}

func TestTheFilesystemProbeRunsBeforeTheSettingsUpdate(t *testing.T) {
	// A probe of an unreachable path can block for tens of seconds, and inside the update it would hold
	// the settings lock that long.
	clips := filepath.Join(t.TempDir(), "probed-before-lock")
	var existedAtUpdate bool
	f := newFixture(t, func(opts *Options) {
		opts.Settings = &interleavedSettingsStore{
			Store:  opts.Settings.(*settings.Store),
			before: func() { existedAtUpdate = isSettingsDir(clips) },
		}
	})

	f.saveSettings(settingsBody{"videoDir": clips})

	if !existedAtUpdate {
		t.Fatal("the folder did not exist yet when the update began")
	}
	if got := f.config.Get().VideoDir; got != clips {
		t.Fatalf("video dir = %q", got)
	}
}

func TestTheOverlapRuleRunsAgainAgainstASaveThatLandedMeanwhile(t *testing.T) {
	// The snapshot check passes with no archives. A concurrent save then adds one inside the new
	// folder, and the check inside the update has to see it and refuse.
	clips := filepath.Join(t.TempDir(), "clips")
	f := newFixture(t, func(opts *Options) {
		store := opts.Settings.(*settings.Store)
		opts.Settings = &interleavedSettingsStore{Store: store, before: func() {
			store.Update(func(s *settings.Settings) {
				s.StorageLocations = archiveSettings(filepath.Join(clips, "inner"), 500)
			})
		}}
	})
	before := f.config.Get().VideoDir

	rec := f.do(http.MethodPut, "/settings", settingsBody{"videoDir": clips})

	wantStatus(t, rec, http.StatusBadRequest)
	if message := failureMessage(t, rec); !strings.Contains(message, "overlaps") {
		t.Fatalf("message = %q", message)
	}
	if got := f.config.Get().VideoDir; got != before {
		t.Fatalf("video dir = %q, want the untouched %q", got, before)
	}
}

func TestTheSettingsSayWhichEncoderAutoSwappedForX264(t *testing.T) {
	f := newFixture(t)
	if got := decode[settingsView](t, f.get("/settings")).AutoEncoderFallbackFrom; got != nil {
		t.Fatalf("autoEncoderFallbackFrom = %q before any swap, want null", *got)
	}

	f.recorder.fellBackFrom("jim_nvenc")
	got := decode[settingsView](t, f.get("/settings")).AutoEncoderFallbackFrom
	if got == nil || *got != "jim_nvenc" {
		t.Fatalf("autoEncoderFallbackFrom = %v, want jim_nvenc", got)
	}

	// Off Auto the swap doesn't apply, so there is nothing to say beside the encoder.
	if err := f.config.Update(func(s *settings.Settings) { s.Encoder = "obs_x264" }); err != nil {
		t.Fatal(err)
	}
	if got := decode[settingsView](t, f.get("/settings")).AutoEncoderFallbackFrom; got != nil {
		t.Fatalf("autoEncoderFallbackFrom = %q with an encoder picked, want null", *got)
	}
}

func TestASaveThatSendsTheFallbackBackStoresNothingOfIt(t *testing.T) {
	// The window sends back what it read, and the swap is the core's to report, not a setting.
	dir := t.TempDir()
	f := newFixture(t, func(opts *Options) {
		config, err := settings.Load(dir, t.TempDir(), quietLog())
		if err != nil {
			t.Fatal(err)
		}
		opts.Settings = config
	})
	f.recorder.fellBackFrom("jim_nvenc")
	body := decode[settingsBody](t, f.get("/settings"))
	if body["autoEncoderFallbackFrom"] != "jim_nvenc" {
		t.Fatalf("GET autoEncoderFallbackFrom = %v", body["autoEncoderFallbackFrom"])
	}

	view := f.saveSettings(body)

	if view.AutoEncoderFallbackFrom == nil || *view.AutoEncoderFallbackFrom != "jim_nvenc" {
		t.Fatalf("response autoEncoderFallbackFrom = %v, want jim_nvenc still", view.AutoEncoderFallbackFrom)
	}
	if got := f.recorder.dropCount(); got != 0 {
		t.Fatalf("the swap was dropped %d times by a save that left the encoder alone", got)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "autoEncoderFallbackFrom") || strings.Contains(string(saved), "jim_nvenc") {
		t.Fatalf("settings.json holds the swap: %s", saved)
	}
}

func TestChangingTheEncoderDropsAutosSwap(t *testing.T) {
	f := newFixture(t)
	f.recorder.fellBackFrom("jim_nvenc")

	// A blank spelled another way is still Auto, so not a change.
	f.saveSettings(settingsBody{"encoder": " "})
	if got := f.recorder.dropCount(); got != 0 {
		t.Fatalf("dropped %d times for Auto saved as Auto", got)
	}

	view := f.saveSettings(settingsBody{"encoder": "obs_x264"})
	if got := f.recorder.dropCount(); got != 1 {
		t.Fatalf("dropped %d times for a new encoder, want once", got)
	}
	if view.AutoEncoderFallbackFrom != nil {
		t.Fatalf("response autoEncoderFallbackFrom = %q, want null", *view.AutoEncoderFallbackFrom)
	}

	f.saveSettings(settingsBody{"encoder": "obs_x264"})
	if got := f.recorder.dropCount(); got != 1 {
		t.Fatalf("dropped %d times, want once: the second save left the encoder alone", got)
	}
}
