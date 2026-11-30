package settings

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A soak import made 0.1.x's folders read-only to the Go app, in the data folder it had then. In the
// library the app owns since the cut-over nothing may stay read-only: its recordings have to be
// deletable and inside the budgets again, and still play.
func TestAdoptingTheReadOnlyFoldersMakesThemTheAppsOwn(t *testing.T) {
	s := defaults()
	s.VideoDir = `D:\Dota2Rec`
	s.StorageLocations = []StorageLocation{{ID: "hdd", Path: `E:\Archive`, CapGB: 500}}
	s.PreviousVideoDirs = []string{`C:\Users\me\Videos\Dota2Rec`}
	s.ReadOnlyDirs = []string{`d:\dota2rec\`, `E:\Archive\older`, `F:\Elsewhere`, "  "}

	adopted := AdoptReadOnlyDirs(&s)

	if len(adopted) != 4 {
		t.Errorf("reported %d folders, want the 4 there were", len(adopted))
	}
	if s.ReadOnlyDirs != nil {
		t.Errorf("readOnlyDirs = %q, want none", s.ReadOnlyDirs)
	}
	for _, path := range []string{`D:\Dota2Rec\a.mp4`, `E:\Archive\older\b.mp4`, `F:\Elsewhere\c.mp4`} {
		if s.IsReadOnly(path) {
			t.Errorf("%s is still read-only", path)
		}
		if !IsUnder(path, s.Roots()) {
			t.Errorf("%s fell out of the folders the app plays and deletes from", path)
		}
	}
	// Only the folder no root covered had to be kept, and the ones already there stay as they were.
	if want := []string{`C:\Users\me\Videos\Dota2Rec`, `F:\Elsewhere`}; !slices.Equal(s.PreviousVideoDirs, want) {
		t.Errorf("previousVideoDirs = %q, want %q", s.PreviousVideoDirs, want)
	}
	if s.VideoDir != `D:\Dota2Rec` || len(s.StorageLocations) != 1 {
		t.Errorf("the video folder or the archive drives changed: %q, %v", s.VideoDir, s.StorageLocations)
	}
}

func TestAdoptingWithNoReadOnlyFoldersChangesNothing(t *testing.T) {
	s := defaults()
	s.VideoDir = `D:\Dota2Rec`
	s.PreviousVideoDirs = []string{`C:\Old`}

	if adopted := AdoptReadOnlyDirs(&s); adopted != nil {
		t.Errorf("reported %q", adopted)
	}
	if !slices.Equal(s.PreviousVideoDirs, []string{`C:\Old`}) || s.ReadOnlyDirs != nil {
		t.Errorf("settings changed: %q, %q", s.PreviousVideoDirs, s.ReadOnlyDirs)
	}
}

// A 0.1.x from before its settings loader kept unknown keys refuses a settings.json with a key it
// doesn't know and falls back to its defaults, so after the adoption the key has to be gone from the
// file itself, not only empty in memory.
func TestTheSavedFileNoLongerCarriesTheKeyOnceTheFoldersAreAdopted(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "video")
	content := `{"videoDir": ` + quote(video) + `, "retentionCapGb": 400, "readOnlyDirs": [` + quote(video) + `]}`
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := Load(dir, video, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Get().ReadOnlyDirs) != 1 {
		t.Fatalf("loaded readOnlyDirs = %q", store.Get().ReadOnlyDirs)
	}

	if err := store.Update(func(s *Settings) { AdoptReadOnlyDirs(s) }); err != nil {
		t.Fatal(err)
	}

	saved, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "readOnlyDirs") {
		t.Fatalf("settings.json still has the key:\n%s", saved)
	}
	reloaded, err := Load(dir, video, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Get(); got.RetentionCapGB != 400 || got.VideoDir != video || len(got.ReadOnlyDirs) != 0 {
		t.Fatalf("reloaded cap %d, video folder %q, readOnlyDirs %q", got.RetentionCapGB, got.VideoDir, got.ReadOnlyDirs)
	}
}

func quote(path string) string {
	return `"` + strings.ReplaceAll(path, `\`, `\\`) + `"`
}
