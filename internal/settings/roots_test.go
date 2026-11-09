package settings

import (
	"errors"
	"reflect"
	"testing"
)

func TestRootsListsActiveAndHistoricalFolders(t *testing.T) {
	s := Settings{
		VideoDir:            `C:\videos`,
		StorageLocations:    []StorageLocation{{ID: "a", Path: `E:\archive`, CapGB: 100}},
		PreviousVideoDirs:   []string{`D:\old-videos`},
		PreviousArchiveDirs: []string{`F:\old-archive`},
	}
	want := []string{`C:\videos`, `E:\archive`, `D:\old-videos`, `F:\old-archive`}
	if got := s.Roots(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Roots = %v, want %v", got, want)
	}
}

func TestIsUnder(t *testing.T) {
	roots := []string{`C:\videos`, "", `E:\Archive\`}
	cases := []struct {
		path string
		want bool
	}{
		{`C:\videos\a.mp4`, true},
		{`C:\videos\thumbs\a.jpg`, true},
		{`c:\VIDEOS\a.mp4`, true},
		{`C:/videos/a.mp4`, true},
		{`e:\archive\a.mp4`, true},
		// A sibling that shares the prefix, the reason for the trailing separator.
		{`C:\videos2\a.mp4`, false},
		// A .. that climbs out of the root is resolved before the comparison.
		{`C:\videos\..\secrets\a.mp4`, false},
		{`D:\elsewhere\a.mp4`, false},
		// The root folder itself holds no file of its own.
		{`C:\videos`, false},
	}
	for _, tc := range cases {
		if got := IsUnder(tc.path, roots); got != tc.want {
			t.Errorf("IsUnder(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestIsUnderADriveRoot(t *testing.T) {
	if !IsUnder(`E:\a.mp4`, []string{`E:\`}) {
		t.Fatal("a file on a drive configured at its root should be inside it")
	}
}

func TestRecordPreviousVideoDir(t *testing.T) {
	s := &Settings{VideoDir: `C:\new`}
	RecordPreviousVideoDir(s, `C:\old`)
	if want := []string{`C:\old`}; !reflect.DeepEqual(s.PreviousVideoDirs, want) {
		t.Fatalf("PreviousVideoDirs = %v", s.PreviousVideoDirs)
	}

	// Recording the same folder again doesn't duplicate it.
	RecordPreviousVideoDir(s, `C:\old`)
	if len(s.PreviousVideoDirs) != 1 {
		t.Fatalf("PreviousVideoDirs = %v", s.PreviousVideoDirs)
	}

	// Blank and unchanged are no-ops.
	RecordPreviousVideoDir(s, "  ")
	RecordPreviousVideoDir(s, `C:\new`)
	if len(s.PreviousVideoDirs) != 1 {
		t.Fatalf("PreviousVideoDirs = %v", s.PreviousVideoDirs)
	}

	// Moving back: the retained folder is the current root again.
	s.VideoDir = `C:\old`
	RecordPreviousVideoDir(s, `C:\new`)
	if want := []string{`C:\new`}; !reflect.DeepEqual(s.PreviousVideoDirs, want) {
		t.Fatalf("PreviousVideoDirs = %v, want %v", s.PreviousVideoDirs, want)
	}
}

func TestRecordPreviousArchiveDirsRetainsWhatTheRootsNoLongerCover(t *testing.T) {
	s := &Settings{VideoDir: `C:\videos`}
	RecordPreviousArchiveDirs(s, []StorageLocation{{Path: ` E:\gone `}, {Path: `C:\videos\inside`}, {Path: "  "}})
	if want := []string{`E:\gone`}; !reflect.DeepEqual(s.PreviousArchiveDirs, want) {
		t.Fatalf("PreviousArchiveDirs = %v, want %v", s.PreviousArchiveDirs, want)
	}
}

func TestRecordPreviousArchiveDirsDedupesAcrossCase(t *testing.T) {
	s := &Settings{VideoDir: `C:\videos`, PreviousArchiveDirs: []string{`E:\gone`}}
	RecordPreviousArchiveDirs(s, []StorageLocation{{Path: `e:\GONE`}})
	if want := []string{`E:\gone`}; !reflect.DeepEqual(s.PreviousArchiveDirs, want) {
		t.Fatalf("PreviousArchiveDirs = %v, want %v", s.PreviousArchiveDirs, want)
	}
}

func TestRecordPreviousArchiveDirsPrunesARetainedFolderThatIsActiveAgain(t *testing.T) {
	s := &Settings{
		VideoDir:            `C:\videos`,
		StorageLocations:    []StorageLocation{{Path: `E:\back`}},
		PreviousArchiveDirs: []string{`e:\BACK`, `C:\videos\sub`, `F:\kept`},
	}
	RecordPreviousArchiveDirs(s, nil)
	if want := []string{`F:\kept`}; !reflect.DeepEqual(s.PreviousArchiveDirs, want) {
		t.Fatalf("PreviousArchiveDirs = %v, want %v", s.PreviousArchiveDirs, want)
	}
}

// A root inside the retained folder covers only its own subtree, not the files directly under it.
func TestRecordPreviousArchiveDirsKeepsAParentOfAnActiveRoot(t *testing.T) {
	s := &Settings{VideoDir: `E:\parent\recordings`, PreviousArchiveDirs: []string{`E:\parent`}}
	RecordPreviousArchiveDirs(s, nil)
	if want := []string{`E:\parent`}; !reflect.DeepEqual(s.PreviousArchiveDirs, want) {
		t.Fatalf("PreviousArchiveDirs = %v, want %v", s.PreviousArchiveDirs, want)
	}
}

func TestTryLeavesTheSettingsAloneWhenRefused(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	refused := errors.New("no")

	err := store.Try(func(s *Settings) error {
		s.FPS = 144
		return refused
	})

	if !errors.Is(err, refused) {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if got := store.Get().FPS; got != 30 {
		t.Fatalf("FPS = %d, want the unchanged 30", got)
	}
	reloaded := load(t, dir)
	if got := reloaded.Get().FPS; got != 30 {
		t.Fatalf("FPS on disk = %d, want the unchanged 30", got)
	}
}

func TestTrySavesWhenAccepted(t *testing.T) {
	dir := t.TempDir()
	store := load(t, dir)
	if err := store.Try(func(s *Settings) error {
		s.FPS = 60
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := load(t, dir).Get().FPS; got != 60 {
		t.Fatalf("FPS on disk = %d", got)
	}
}
