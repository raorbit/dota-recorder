package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// clipFixture is a fixture with a parent match and an archive drive configured, so a clip can live
// under the video folder or the archive and pass the containment check either way.
type clipFixture struct {
	*fixture
	matchID    int64
	archiveDir string
}

func newClipFixture(t *testing.T, customize ...func(*Options)) *clipFixture {
	t.Helper()
	f := newFixture(t, customize...)
	archiveDir := t.TempDir()
	err := f.config.Update(func(s *settings.Settings) {
		s.StorageLocations = []settings.StorageLocation{{ID: "archive", Path: archiveDir, CapGB: 100}}
	})
	if err != nil {
		t.Fatal(err)
	}
	matchID := f.insertMatch(store.NewMatch{Hero: "rubick", VideoPath: filepath.Join(f.videoDir, "match.mp4")})
	return &clipFixture{fixture: f, matchID: matchID, archiveDir: archiveDir}
}

func (f *clipFixture) clipAt(videoPath, thumbPath string) int64 {
	f.t.Helper()
	clip := store.NewClip{ParentMatchID: f.matchID, StartOffsetS: 0, EndOffsetS: 5, VideoPath: videoPath, ThumbPath: thumbPath}
	if videoPath != "" {
		clip.FileSizeBytes = ptr(int64(3))
	}
	return f.insertClip(clip)
}

func (f *clipFixture) clipIsGone(id int64) bool {
	f.t.Helper()
	_, err := f.db.FindClip(context.Background(), id)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return false
}

func (f *clipFixture) deleteClipRoute(id int64) {
	f.t.Helper()
	wantStatus(f.t, f.do(http.MethodDelete, fmt.Sprintf("/clips/%d", id), nil), http.StatusNoContent)
}

// outsideClipFile writes a real file in a folder that isn't a storage root, so a 404 or a skipped
// delete on it can only come from the containment check.
func outsideClipFile(t *testing.T, f *clipFixture, name string) string {
	t.Helper()
	path := writeFile(t, filepath.Join(t.TempDir(), name), testBytes(3))
	if settings.IsUnder(path, f.config.Get().Roots()) {
		t.Fatalf("%s is inside the storage roots, so the test proves nothing", path)
	}
	return path
}

// tapEvents registers a session on the Hub directly, so a test sees what the library's socket would
// be sent without opening one.
func tapEvents(t *testing.T, hub *Hub) *session {
	t.Helper()
	s := newSession()
	s.takesKept = true
	if !hub.add(s) {
		t.Fatal("the hub refused a session")
	}
	t.Cleanup(func() { hub.remove(s) })
	return s
}

func TestListingClipsReturnsEveryClipAndAMatchsOwn(t *testing.T) {
	f := newClipFixture(t)
	other := f.insertMatch(store.NewMatch{Hero: "puck"})
	own := f.clipAt("", "")
	f.insertClip(store.NewClip{ParentMatchID: other, StartOffsetS: 0, EndOffsetS: 5})

	rec := f.get("/clips")
	wantStatus(t, rec, http.StatusOK)
	if all := decode[[]clipJSON](t, rec); len(all) != 2 {
		t.Fatalf("GET /clips: %d clips, want 2", len(all))
	}

	rec = f.get(fmt.Sprintf("/matches/%d/clips", f.matchID))
	wantStatus(t, rec, http.StatusOK)
	mine := decode[[]clipJSON](t, rec)
	if len(mine) != 1 || mine[0].ID != own || mine[0].ParentMatchID != f.matchID {
		t.Fatalf("the match's clips = %+v, want only clip %d", mine, own)
	}

	wantStatus(t, f.get("/matches/999999/clips"), http.StatusNotFound)
}

func TestCuttingAClipForAnUnknownMatchIsNotFound(t *testing.T) {
	f := newClipFixture(t)
	rec := f.do(http.MethodPost, "/matches/999999/clips", map[string]any{"startOffsetS": 0, "endOffsetS": 5})
	wantStatus(t, rec, http.StatusNotFound)
}

func TestCuttingAClipQueuesItAndAnswersWithThePendingRow(t *testing.T) {
	f := newClipFixture(t)
	events := tapEvents(t, f.hub)

	rec := f.do(http.MethodPost, fmt.Sprintf("/matches/%d/clips", f.matchID),
		map[string]any{"startOffsetS": 30, "endOffsetS": 45.5, "label": "triple kill"})

	wantStatus(t, rec, http.StatusAccepted)
	row := decode[clipJSON](t, rec)
	if row.ParentMatchID != f.matchID || row.Kind != "manual" || row.Status != "pending" {
		t.Fatalf("row = %+v, want a pending manual clip of match %d", row, f.matchID)
	}
	if row.StartOffsetS != 30 || row.EndOffsetS != 45.5 || row.Label == nil || *row.Label != "triple kill" {
		t.Fatalf("row = %+v", row)
	}
	if row.VideoPath != nil {
		t.Fatalf("video path = %q before anything was cut", *row.VideoPath)
	}
	if _, err := f.db.FindClip(context.Background(), row.ID); err != nil {
		t.Fatalf("the clip was not stored: %v", err)
	}
	// Every open view hears about it, so the player's strip shows the pending clip at once.
	select {
	case raw := <-events.frames:
		var frame hubFrame
		if err := json.Unmarshal(raw, &frame); err != nil || frame.Type != "clip.created" {
			t.Fatalf("frame = %s, err = %v, want clip.created", raw, err)
		}
	case <-time.After(hubTestTimeout):
		t.Fatal("no clip.created frame arrived")
	}
}

func TestABadClipRequestIsRefusedWithAReasonAndStoresNothing(t *testing.T) {
	f := newClipFixture(t)
	noVideo := f.insertMatch(store.NewMatch{Hero: "lina"})
	cases := []struct {
		name    string
		matchID int64
		body    any
		want    string
	}{
		{"an empty range", f.matchID, map[string]any{"startOffsetS": 30, "endOffsetS": 30}, "empty range"},
		{"a range longer than the limit", f.matchID, map[string]any{"startOffsetS": 0, "endOffsetS": 5 * 60 * 60}, "exceeds max"},
		{"a label longer than the limit", f.matchID, map[string]any{"startOffsetS": 0, "endOffsetS": 5, "label": strings.Repeat("x", 201)}, "label exceeds"},
		{"a match with no recording", noVideo, map[string]any{"startOffsetS": 0, "endOffsetS": 5}, "no recorded video"},
		// JSON has no NaN or infinity, so a number too large for a float is the nearest a client gets.
		{"a number that isn't finite", f.matchID, `{"startOffsetS": 1e999, "endOffsetS": 5}`, "invalid request body"},
		{"no body", f.matchID, nil, "request body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(http.MethodPost, fmt.Sprintf("/matches/%d/clips", tc.matchID), tc.body)

			wantStatus(t, rec, http.StatusBadRequest)
			if message := failureMessage(t, rec); !strings.Contains(message, tc.want) {
				t.Fatalf("message = %q, want it to mention %q", message, tc.want)
			}
		})
	}
	clips, err := f.db.FindAllClips(context.Background())
	if err != nil || len(clips) != 0 {
		t.Fatalf("clips = %d, err = %v, want none stored", len(clips), err)
	}
}

func TestStarringAClipSavesItAndReturnsTheRow(t *testing.T) {
	f := newClipFixture(t)
	id := f.clipAt(filepath.Join(f.videoDir, "c.mp4"), "")

	rec := f.do(http.MethodPatch, fmt.Sprintf("/clips/%d", id), map[string]any{"starred": true})
	wantStatus(t, rec, http.StatusOK)
	row := decode[clipJSON](t, rec)
	if row.ID != id || !row.Starred {
		t.Fatalf("row = %+v, want clip %d starred", row, id)
	}
	stored, err := f.db.FindClip(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.Starred {
		t.Fatal("the star was echoed back but not saved")
	}
}

func TestStarringAnUnknownClipIsNotFound(t *testing.T) {
	f := newClipFixture(t)
	wantStatus(t, f.do(http.MethodPatch, "/clips/999999", map[string]any{"starred": true}), http.StatusNotFound)
}

func TestAClipUnderAStorageRootStreams(t *testing.T) {
	f := newClipFixture(t)
	cases := map[string]func() string{
		"the video folder": func() string { return f.storedFile("inside.mp4", 3) },
		// Archived clips must stay playable.
		"an archive drive": func() string {
			return writeFile(t, filepath.Join(f.archiveDir, "archived.mp4"), testBytes(3))
		},
	}
	for name, file := range cases {
		t.Run(name, func(t *testing.T) {
			id := f.clipAt(file(), "")
			wantStatus(t, f.get(fmt.Sprintf("/clips/%d/video/stream", id)), http.StatusOK)
		})
	}
}

func TestAClipFileOutsideTheStorageRootsIsNotFound(t *testing.T) {
	f := newClipFixture(t)
	video := f.clipAt(outsideClipFile(t, f, "clip-outside.mp4"), "")
	thumb := f.clipAt(filepath.Join(f.videoDir, "c.mp4"), outsideClipFile(t, f, "clip-thumb-outside.jpg"))
	cases := map[string]string{
		"video": fmt.Sprintf("/clips/%d/video/stream", video),
		"thumb": fmt.Sprintf("/clips/%d/thumb", thumb),
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			rec := f.get(target)
			wantStatus(t, rec, http.StatusNotFound)
			if got := failureMessage(t, rec); !strings.Contains(got, "outside the configured storage roots") {
				t.Fatalf("message = %q, want the containment reason", got)
			}
		})
	}
}

func TestStreamingAnUnknownClipIsNotFound(t *testing.T) {
	f := newClipFixture(t)
	wantStatus(t, f.get("/clips/999999/video/stream"), http.StatusNotFound)
}

func TestDeletingAClipRemovesItsFilesAndItsRow(t *testing.T) {
	f := newClipFixture(t)
	vod := f.storedFile("del.mp4", 3)
	thumb := f.storedFile("del.jpg", 2)
	id := f.clipAt(vod, thumb)

	f.deleteClipRoute(id)

	if !f.clipIsGone(id) {
		t.Fatal("the row is still there")
	}
	if fileExists(vod) || fileExists(thumb) {
		t.Fatal("the clip's files are still on disk")
	}
}

// Nothing would ever find the file of a clip whose row is gone.
func TestDeletingAClipWhoseVideoIsInUseChangesNothing(t *testing.T) {
	f := newFixture(t)
	video := f.storedFile(filepath.Join("clips", "in-use.mp4"), 3)
	matchID := f.insertMatch(store.NewMatch{})
	id := f.insertClip(store.NewClip{ParentMatchID: matchID, VideoPath: video})
	holdOpen(t, video)

	rec := f.do(http.MethodDelete, fmt.Sprintf("/clips/%d", id), nil)

	wantStatus(t, rec, http.StatusConflict)
	if row, err := f.db.FindClip(context.Background(), id); err != nil || row.VideoPath != video {
		t.Fatalf("row = %+v, err = %v, want it still pointing at its video", row, err)
	}
	if !fileExists(video) {
		t.Fatal("a refused delete removed the file")
	}
}

func TestDeletingAClipTellsEveryWindow(t *testing.T) {
	// The player's clip strip and the Clips bucket both drop the row on this frame, and neither polls.
	f := newClipFixture(t)
	id := f.clipAt(filepath.Join(f.videoDir, "evt.mp4"), "")
	tap := tapEvents(t, f.hub)

	f.deleteClipRoute(id)

	var frame []byte
	select {
	case frame = <-tap.frames:
	case <-time.After(2 * time.Second):
		t.Fatal("no frame was sent")
	}
	var got struct {
		Type    string `json:"type"`
		Payload struct {
			ClipID        int64 `json:"clipId"`
			ParentMatchID int64 `json:"parentMatchId"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(frame, &got); err != nil {
		t.Fatalf("frame is not JSON: %v (%q)", err, frame)
	}
	if got.Type != "clip.deleted" || got.Payload.ClipID != id || got.Payload.ParentMatchID != f.matchID {
		t.Fatalf("frame = %s, want clip.deleted for clip %d of match %d", frame, id, f.matchID)
	}
}

func TestDeletingAClipLeavesAFileOutsideTheStorageRoots(t *testing.T) {
	f := newClipFixture(t)
	outside := outsideClipFile(t, f, "clip-del-outside.mp4")
	id := f.clipAt(outside, "")

	f.deleteClipRoute(id)

	if !f.clipIsGone(id) {
		t.Fatal("the row is still there")
	}
	if !fileExists(outside) {
		t.Fatal("the delete removed a file outside the storage roots")
	}
}

func TestDeletingAClipUnlinksThePathsReadUnderTheLock(t *testing.T) {
	lock := &hookedLock{}
	f := newClipFixture(t, func(opts *Options) { opts.Maintenance = lock })
	staleVod := f.storedFile("stale.mp4", 3)
	staleThumb := f.storedFile("stale.jpg", 1)
	movedVod := writeFile(t, filepath.Join(f.archiveDir, "moved.mp4"), testBytes(3))
	movedThumb := writeFile(t, filepath.Join(f.archiveDir, "moved.jpg"), testBytes(1))
	id := f.clipAt(staleVod, staleThumb)
	// The archiver moves the clip to the archive drive after the delete's probe has read the old paths.
	lock.beforeLock = func() {
		if err := f.db.UpdateClipVideoPath(context.Background(), id, movedVod, movedThumb); err != nil {
			t.Error(err)
		}
	}

	f.deleteClipRoute(id)

	if !f.clipIsGone(id) {
		t.Fatal("the row is still there")
	}
	if fileExists(movedVod) || fileExists(movedThumb) {
		t.Fatal("the repointed files are still on disk, stranding the archived copy")
	}
	// In a real move the archiver has already removed these. Here they prove which paths were used.
	if !fileExists(staleVod) || !fileExists(staleThumb) {
		t.Fatal("the delete unlinked the paths its probe read")
	}
}

func TestDeletingAClipReleasesTheMaintenanceLock(t *testing.T) {
	f := newClipFixture(t)
	id := f.clipAt(filepath.Join(f.videoDir, "gone.mp4"), "")

	f.deleteClipRoute(id)

	if !f.clipIsGone(id) {
		t.Fatal("the row is still there")
	}
	// sync.Mutex isn't reentrant, so this fails if the delete kept any hold.
	if !f.lock.TryLock() {
		t.Fatal("the delete kept the maintenance lock, which would stall the archiver and the sweeper")
	}
	f.lock.Unlock()
}
