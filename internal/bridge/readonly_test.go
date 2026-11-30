package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// readOnlyLibrary adds a read-only folder to the fixture's settings, as an import from 0.1.x does, and
// returns it.
func readOnlyLibrary(t *testing.T, f *fixture) string {
	t.Helper()
	dir := t.TempDir()
	if err := f.config.Update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{dir} }); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestARecordingInAReadOnlyFolderPlays(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	video := writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(64))
	id := f.insertMatch(store.NewMatch{VideoPath: video})

	rec := f.get(fmt.Sprintf("/matches/%d/video/stream", id))

	wantStatus(t, rec, http.StatusOK)
	if rec.Body.Len() != 64 {
		t.Fatalf("served %d bytes, want 64", rec.Body.Len())
	}
}

// wantRefusedAsImported checks a delete was answered 409 with the message for an imported row.
func wantRefusedAsImported(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rec, http.StatusConflict)
	if message := failureMessage(t, rec); !strings.Contains(message, "imported from another app's library") {
		t.Fatalf("message = %q", message)
	}
}

// The library was imported from another app that still owns the files. A delete here could only take
// the row out of this library: the recording would stay on disk and in the other app's library, and
// the window would show it as deleted. So it is refused and nothing changes.
func TestDeletingAnImportedMatchIsRefusedAndChangesNothing(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	video := writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))
	thumb := writeFile(t, filepath.Join(library, "imported.jpg"), testBytes(1))
	id := f.insertMatch(store.NewMatch{VideoPath: video, ThumbPath: thumb})

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)

	wantRefusedAsImported(t, rec)
	got, err := f.db.FindMatch(context.Background(), id)
	if err != nil {
		t.Fatalf("the row went: %v", err)
	}
	if got.VideoPath != video || got.ThumbPath != thumb {
		t.Fatalf("the row lost its files: video %q, thumbnail %q", got.VideoPath, got.ThumbPath)
	}
	if !fileExists(video) || !fileExists(thumb) {
		t.Fatal("a file in the read-only folder was deleted")
	}
}

// With a clip cut from it the row would stay and only lose its video. That is as wrong: the file
// would still be there.
func TestDeletingAnImportedMatchWithAClipIsRefusedToo(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	video := writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))
	id := f.insertMatch(store.NewMatch{VideoPath: video})
	f.insertClip(store.NewClip{ParentMatchID: id, EndOffsetS: 5, VideoPath: f.storedFile("clips/cut-here.mp4", 3)})

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)

	wantRefusedAsImported(t, rec)
	got, err := f.db.FindMatch(context.Background(), id)
	if err != nil {
		t.Fatalf("the row went: %v", err)
	}
	if got.VideoPath != video {
		t.Fatalf("the row's video is %q, want it kept", got.VideoPath)
	}
}

// A row the import brought without a recording has no file to tell it by. It sits below a row that
// has one, which no row made here can.
func TestDeletingAnImportedMatchWithNoRecordingIsRefused(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	bare := f.insertMatch(store.NewMatch{})
	f.insertMatch(store.NewMatch{VideoPath: writeFile(t, filepath.Join(library, "later.mp4"), testBytes(3))})

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", bare), nil)

	wantRefusedAsImported(t, rec)
	if matchIsGone(t, f, bare) {
		t.Fatal("the row went")
	}
}

func TestARecordingMadeHereStillDeletesBesideAnImportedLibrary(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	imported := writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))
	f.insertMatch(store.NewMatch{VideoPath: imported})
	video := f.storedFile("own.mp4", 3)
	own := f.insertMatch(store.NewMatch{VideoPath: video})
	// One of this app's that left no file, a failed recording say. It came after the import. A row
	// the import brought without a file, above every imported row that has one, looks the same and
	// is deleted the same: the one case the id can't tell.
	bare := f.insertMatch(store.NewMatch{})

	for name, id := range map[string]int64{"with its file": own, "without a file": bare} {
		if got := deleteMatchRoute(t, f, id); got != "deleted" {
			t.Errorf("%s: outcome = %q, want deleted", name, got)
		}
		if !matchIsGone(t, f, id) {
			t.Errorf("%s: the row is still there", name)
		}
	}
	if fileExists(video) {
		t.Error("this app's recording is still on disk")
	}
	if !fileExists(imported) {
		t.Error("the imported recording was deleted")
	}
}

func TestDeletingAnImportedClipIsRefusedAndChangesNothing(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	video := writeFile(t, filepath.Join(library, "clip.mp4"), testBytes(3))
	thumb := writeFile(t, filepath.Join(library, "clip.jpg"), testBytes(1))
	parent := f.insertMatch(store.NewMatch{})
	// One the import brought without a file: a cut that failed in the other app.
	bare := f.insertClip(store.NewClip{ParentMatchID: parent, EndOffsetS: 5, Status: "failed"})
	id := f.insertClip(store.NewClip{ParentMatchID: parent, EndOffsetS: 5, VideoPath: video, ThumbPath: thumb})

	for name, clip := range map[string]int64{"with its file": id, "without a file": bare} {
		rec := f.do(http.MethodDelete, fmt.Sprintf("/clips/%d", clip), nil)

		wantRefusedAsImported(t, rec)
		if _, err := f.db.FindClip(context.Background(), clip); err != nil {
			t.Errorf("%s: the row went: %v", name, err)
		}
	}
	if !fileExists(video) || !fileExists(thumb) {
		t.Fatal("a file in the read-only folder was deleted")
	}
}

func TestAClipCutHereFromAnImportedMatchStillDeletes(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	parent := f.insertMatch(store.NewMatch{VideoPath: writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))})
	f.insertClip(store.NewClip{ParentMatchID: parent, EndOffsetS: 5, VideoPath: writeFile(t, filepath.Join(library, "clip.mp4"), testBytes(3))})
	video := f.storedFile("clips/cut-here.mp4", 3)
	own := f.insertClip(store.NewClip{ParentMatchID: parent, EndOffsetS: 5, VideoPath: video})
	// A cut made here that failed and left no file.
	bare := f.insertClip(store.NewClip{ParentMatchID: parent, EndOffsetS: 5, Status: "failed"})

	for name, clip := range map[string]int64{"with its file": own, "without a file": bare} {
		rec := f.do(http.MethodDelete, fmt.Sprintf("/clips/%d", clip), nil)

		wantStatus(t, rec, http.StatusNoContent)
		if _, err := f.db.FindClip(context.Background(), clip); err == nil {
			t.Errorf("%s: the row is still there", name)
		}
	}
	if fileExists(video) {
		t.Error("the clip cut here is still on disk")
	}
}

// The request is refused before it reaches the queue. The delete under the lock is the one that
// acts, so it asks again.
func TestTheDeleteUnderTheLockRefusesAnImportedRowToo(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	match := f.insertMatch(store.NewMatch{VideoPath: writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3)), CreatedAt: 7})
	clip := f.insertClip(store.NewClip{ParentMatchID: match, EndOffsetS: 5, VideoPath: writeFile(t, filepath.Join(library, "clip.mp4"), testBytes(3)), CreatedAt: 8})
	ctx := context.Background()

	_, matchErr := f.server.deleteMatchUnderLock(ctx, match, 7)
	clipErr := f.server.deleteClipUnderLock(ctx, clip, 8, match)

	for name, err := range map[string]error{"the recording": matchErr, "the clip": clipErr} {
		var refused *apiError
		if !errors.As(err, &refused) || refused.status != http.StatusConflict {
			t.Errorf("%s: err = %v, want a 409", name, err)
		}
	}
	if _, err := f.db.FindMatch(ctx, match); err != nil {
		t.Errorf("the recording's row went: %v", err)
	}
	if _, err := f.db.FindClip(ctx, clip); err != nil {
		t.Errorf("the clip's row went: %v", err)
	}
}

// A recording whose video is gone can still name its thumbnail. That is enough to tell by.
func TestDeletingAnImportedMatchWithOnlyAThumbnailIsRefused(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	thumb := writeFile(t, filepath.Join(library, "imported.jpg"), testBytes(1))
	id := f.insertMatch(store.NewMatch{ThumbPath: thumb})

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)

	wantRefusedAsImported(t, rec)
	if matchIsGone(t, f, id) || !fileExists(thumb) {
		t.Fatal("the row or its thumbnail went")
	}
}

// The other app's settings name the folders it uses now. A recording it made in a folder they no
// longer name lies outside every folder this app knows: its file would be left like one in a
// read-only folder, and nothing about its path says whose it is. Its id does.
func TestDeletingAnImportedMatchOutsideEveryFolderIsRefused(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	video := writeFile(t, filepath.Join(t.TempDir(), "old-folder.mp4"), testBytes(3))
	id := f.insertMatch(store.NewMatch{VideoPath: video})
	f.insertMatch(store.NewMatch{VideoPath: writeFile(t, filepath.Join(library, "later.mp4"), testBytes(3))})

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)

	wantRefusedAsImported(t, rec)
	got, err := f.db.FindMatch(context.Background(), id)
	if err != nil {
		t.Fatalf("the row went: %v", err)
	}
	if got.VideoPath != video || !fileExists(video) {
		t.Fatalf("the row's video is %q, on disk: %v", got.VideoPath, fileExists(video))
	}
}

// A refused delete is over when it is answered. It doesn't wait behind a storage pass, nothing is
// left in the queue, and no view is told a row went.
func TestARefusedDeleteIsNotQueuedAndAnnouncesNothing(t *testing.T) {
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	library := readOnlyLibrary(t, f)
	id := f.insertMatch(store.NewMatch{VideoPath: writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))})
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	rec := answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), hubTestTimeout)

	wantRefusedAsImported(t, rec)
	if got := f.server.deletes.Pending(); len(got.MatchIDs) != 0 || len(got.ClipIDs) != 0 {
		t.Fatalf("pending = %+v, want nothing", got)
	}
	release()
	noFrameOf(t, tap, "match.deleted")
}

// A folder can become read-only while a delete waits its turn. The delete under the lock asks again,
// and with no request left to answer, a frame says why nothing was deleted.
func TestADeleteQueuedBeforeItsFolderBecameReadOnlyIsRefusedWhenItRuns(t *testing.T) {
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	library := t.TempDir()
	video := writeFile(t, filepath.Join(library, "imported.mp4"), testBytes(3))
	id := f.insertMatch(store.NewMatch{VideoPath: video})
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), hubTestTimeout))
	if err := f.config.Update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{library} }); err != nil {
		t.Fatal(err)
	}
	release()

	var got deleteFailure
	if err := json.Unmarshal(nextFrameOf(t, tap, "delete.failed").Payload, &got); err != nil {
		t.Fatal(err)
	}
	if want := (deleteFailure{Kind: "match", ID: id, Message: importedMatchMessage}); got != want {
		t.Fatalf("delete.failed = %+v, want %+v", got, want)
	}
	if matchIsGone(t, f, id) || !fileExists(video) {
		t.Fatal("the row or its file went")
	}
	if pending := f.server.deletes.Pending(); len(pending.MatchIDs) != 0 {
		t.Fatalf("pending = %+v after the delete was refused", pending)
	}
}

// Recording or archiving into the imported library would mix files this app sweeps with files it
// must never touch.
func TestStorageCannotBePointedIntoAReadOnlyFolder(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	elsewhere := t.TempDir()
	cases := map[string]map[string]any{
		"the video folder is the read-only folder":     {"videoDir": library},
		"the video folder is inside it":                {"videoDir": filepath.Join(library, "new")},
		"the video folder contains it":                 {"videoDir": filepath.Dir(library)},
		"an archive drive is the read-only folder":     {"storageLocations": []map[string]any{{"id": "a", "path": library, "capGb": 10}}},
		"an archive drive is inside it, video is fine": {"videoDir": elsewhere, "storageLocations": []map[string]any{{"id": "a", "path": filepath.Join(library, "arch"), "capGb": 10}}},
	}
	before := f.config.Get()
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			rec := f.do(http.MethodPut, "/settings", body)

			wantStatus(t, rec, http.StatusBadRequest)
			if message := failureMessage(t, rec); !strings.Contains(message, "read-only folder") {
				t.Fatalf("message = %q", message)
			}
			if f.config.Get() != before {
				t.Fatal("a refused save changed the settings")
			}
		})
	}
}

func TestStorageUsageLeavesReadOnlyFilesOut(t *testing.T) {
	f := newFixture(t)
	library := readOnlyLibrary(t, f)
	f.insertMatch(store.NewMatch{VideoPath: filepath.Join(library, "imported.mp4"), FileSizeBytes: ptr(int64(9_000)), Starred: true})
	f.insertMatch(store.NewMatch{VideoPath: filepath.Join(f.videoDir, "own.mp4"), FileSizeBytes: ptr(int64(1_000))})

	rec := f.get("/storage/usage")

	wantStatus(t, rec, http.StatusOK)
	usage := decode[storageUsage](t, rec)
	if usage.TotalBytes != 1_000 || usage.StarredBytes != 0 {
		t.Fatalf("usage = %+v, want only the app's own 1000 bytes", usage)
	}
}

// The window is never told about the read-only folders: it has no control for them, and a settings
// save that echoed them back could not change them anyway.
func TestTheSettingsDoNotShowTheReadOnlyFolders(t *testing.T) {
	f := newFixture(t)
	readOnlyLibrary(t, f)

	rec := f.get("/settings")

	if strings.Contains(rec.Body.String(), "readOnly") {
		t.Fatalf("settings = %s", rec.Body.String())
	}
	wantStatus(t, f.do(http.MethodPut, "/settings", map[string]any{"fps": 60}), http.StatusOK)
	if got := f.config.Get().ReadOnlyDirs; len(got) != 1 {
		t.Fatalf("read-only folders after an unrelated save = %v", got)
	}
}
