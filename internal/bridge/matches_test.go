package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// matchFields is every key of a row as the renderer reads it (MatchSummary in client.ts).
var matchFields = []string{
	"id", "dotaMatchId", "recordKind", "enrichmentState", "hero", "kills", "deaths", "assists", "gpm",
	"xpm", "netWorth", "lastHits", "result", "lobbyType", "gameMode", "rankTier", "mmrDelta", "durationS",
	"playedAt", "videoPath", "thumbPath", "fileSizeBytes", "starred", "createdAt", "recordStartedWallMs",
}

// listMatchesRaw reads GET /matches keeping each value as it was written, so a test can tell an
// integer from a float and a null from a missing key.
func listMatchesRaw(t *testing.T, f *fixture) []map[string]json.RawMessage {
	t.Helper()
	rec := f.get("/matches")
	wantStatus(t, rec, http.StatusOK)
	return decode[[]map[string]json.RawMessage](t, rec)
}

func wantMatchFields(t *testing.T, row map[string]json.RawMessage) {
	t.Helper()
	keys := make([]string, 0, len(row))
	for key := range row {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	want := slices.Clone(matchFields)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("keys = %v, want %v", keys, want)
	}
}

// matchWithVideo inserts a minimal recording pointing at videoPath.
func matchWithVideo(f *fixture, videoPath string) int64 {
	f.t.Helper()
	return f.insertMatch(store.NewMatch{Hero: "rubick", VideoPath: videoPath})
}

// getMatchVideo asks for a recording's stream, with a Range header when rangeHeader isn't blank.
func getMatchVideo(f *fixture, id int64, rangeHeader string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/matches/%d/video/stream", id), nil)
	req.Header.Set(TokenHeader, testToken)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	rec := httptest.NewRecorder()
	f.server.ServeHTTP(rec, req)
	return rec
}

func deleteMatchRoute(t *testing.T, f *fixture, id int64) string {
	t.Helper()
	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)
	wantStatus(t, rec, http.StatusOK)
	return decode[map[string]string](t, rec)["outcome"]
}

func matchIsGone(t *testing.T, f *fixture, id int64) bool {
	t.Helper()
	rec := f.get(fmt.Sprintf("/matches/%d", id))
	switch rec.Code {
	case http.StatusNotFound:
		return true
	case http.StatusOK:
		return false
	}
	t.Fatalf("GET match %d: status = %d (body %q)", id, rec.Code, rec.Body.String())
	return false
}

func TestAMatchRowHasTheRendererShape(t *testing.T) {
	f := newFixture(t)
	id := f.insertMatch(store.NewMatch{
		DotaMatchID:         ptr(int64(7_894)),
		RecordKind:          "match",
		EnrichmentState:     "enriched",
		Hero:                "rubick",
		Kills:               ptr(5),
		Deaths:              ptr(2),
		Assists:             ptr(12),
		Gpm:                 ptr(412),
		Xpm:                 ptr(588),
		NetWorth:            ptr(11_000),
		LastHits:            ptr(129),
		Result:              "win",
		LobbyType:           ptr(7),
		GameMode:            ptr(22),
		RankTier:            ptr(54),
		DurationS:           ptr(2_344),
		PlayedAt:            ptr(int64(1_719_000_000_000)),
		VideoPath:           "D:/vods/rubick.mp4",
		ThumbPath:           "D:/vods/rubick.jpg",
		FileSizeBytes:       ptr(int64(123_456_789)),
		CreatedAt:           1_719_000_001_000,
		RecordStartedWallMs: ptr(int64(1_718_999_999_000)),
	})

	rows := listMatchesRaw(t, f)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	row := rows[0]
	// The keys are exact, which also rules out the old mockup's matchId and category.
	wantMatchFields(t, row)
	if got := string(row["id"]); got != strconv.FormatInt(id, 10) {
		t.Fatalf("id = %s, want the integer %d", got, id)
	}
	if got := string(row["playedAt"]); got != "1719000000000" {
		t.Fatalf("playedAt = %s, want the integer 1719000000000", got)
	}
}

func TestAMatchWithNoPlayedAtHasTheSameShapeWithANull(t *testing.T) {
	f := newFixture(t)
	f.insertMatch(store.NewMatch{RecordKind: "match", EnrichmentState: "pending", Hero: "rubick"})

	rows := listMatchesRaw(t, f)
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	wantMatchFields(t, rows[0])
	if got := string(rows[0]["playedAt"]); got != "null" {
		t.Fatalf("playedAt = %s, want null", got)
	}
}

func TestDeletingAMatchWithoutClipsRemovesTheRowItsFilesAndItsMarkers(t *testing.T) {
	f := newFixture(t)
	vod := f.storedFile("match.mp4", 3)
	thumb := f.storedFile("match.jpg", 2)
	id := f.insertMatch(store.NewMatch{VideoPath: vod, ThumbPath: thumb})
	if _, err := f.db.InsertMarker(context.Background(), id, "death", 12.5, nil, "died", "gsi"); err != nil {
		t.Fatal(err)
	}

	// The outcome tells the renderer which branch was taken, so its local copy never guesses.
	if got := deleteMatchRoute(t, f, id); got != "deleted" {
		t.Fatalf("outcome = %q, want deleted", got)
	}
	if !matchIsGone(t, f, id) {
		t.Fatal("the row is still there")
	}
	if fileExists(vod) || fileExists(thumb) {
		t.Fatal("the recording's files are still on disk")
	}
	markers, err := f.db.FindMarkers(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 0 {
		t.Fatalf("%d markers outlived their match", len(markers))
	}
}

func TestDeletingAMatchWithClipsRemovesOnlyTheRecording(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	vod := f.storedFile("match.mp4", 3)
	thumb := f.storedFile("match.jpg", 2)
	id := f.insertMatch(store.NewMatch{VideoPath: vod, ThumbPath: thumb, FileSizeBytes: ptr(int64(3))})
	if _, err := f.db.InsertMarker(ctx, id, "death", 12.5, nil, "died", "gsi"); err != nil {
		t.Fatal(err)
	}
	clipVod := f.storedFile("clip.mp4", 3)
	clipThumb := f.storedFile("clip.jpg", 1)
	f.insertClip(store.NewClip{ParentMatchID: id, StartOffsetS: 10, EndOffsetS: 20, Label: "carve",
		VideoPath: clipVod, ThumbPath: clipThumb, FileSizeBytes: ptr(int64(3))})

	if got := deleteMatchRoute(t, f, id); got != "stubbed" {
		t.Fatalf("outcome = %q, want stubbed", got)
	}
	if fileExists(vod) || fileExists(thumb) {
		t.Fatal("the recording's files are still on disk")
	}
	// The row stays as the stub a retention sweep leaves, because the clips cascade with it.
	rec := f.get(fmt.Sprintf("/matches/%d", id))
	wantStatus(t, rec, http.StatusOK)
	row := decode[matchJSON](t, rec)
	if row.VideoPath != nil || row.ThumbPath != nil || row.FileSizeBytes != nil {
		t.Fatalf("stub still has video %v, thumb %v, size %v", row.VideoPath, row.ThumbPath, row.FileSizeBytes)
	}
	markers, err := f.db.FindMarkers(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(markers) != 1 {
		t.Fatalf("%d markers, want the 1 the stub keeps", len(markers))
	}
	// A clip only goes through its own delete.
	clips, err := f.db.FindClipsByMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 1 {
		t.Fatalf("%d clips, want 1", len(clips))
	}
	if !fileExists(clipVod) || !fileExists(clipThumb) {
		t.Fatal("deleting the match deleted its clip's files")
	}
}

func TestDeletingAStubAgainRemovesItOnceItsClipsAreGone(t *testing.T) {
	f := newFixture(t)
	id := f.insertMatch(store.NewMatch{VideoPath: f.storedFile("match.mp4", 3)})
	clipID := f.insertClip(store.NewClip{ParentMatchID: id, StartOffsetS: 10, EndOffsetS: 20, Label: "carve"})

	if got := deleteMatchRoute(t, f, id); got != "stubbed" {
		t.Fatalf("first delete: outcome = %q, want stubbed", got)
	}
	if matchIsGone(t, f, id) {
		t.Fatal("the stub went with the first delete")
	}

	if err := f.db.DeleteClip(context.Background(), clipID); err != nil {
		t.Fatal(err)
	}
	if got := deleteMatchRoute(t, f, id); got != "deleted" {
		t.Fatalf("second delete: outcome = %q, want deleted", got)
	}
	if !matchIsGone(t, f, id) {
		t.Fatal("the stub is still there")
	}
}

func TestDeletingAMatchTellsEveryWindowWhichBranchItTook(t *testing.T) {
	// A delete can wait behind an archive pass long after the asking window stopped listening, so the
	// list drops or stubs the row on this frame rather than on the response.
	f := newFixture(t)
	clipless := f.insertMatch(store.NewMatch{VideoPath: f.storedFile("gone.mp4", 3)})
	clipped := f.insertMatch(store.NewMatch{VideoPath: f.storedFile("kept.mp4", 3)})
	f.insertClip(store.NewClip{ParentMatchID: clipped, StartOffsetS: 10, EndOffsetS: 20, Label: "carve"})
	tap := tapEvents(t, f.hub)

	for id, want := range map[int64]string{clipless: "deleted", clipped: "stubbed"} {
		deleteMatchRoute(t, f, id)

		var raw []byte
		select {
		case raw = <-tap.frames:
		case <-time.After(hubTestTimeout):
			t.Fatalf("no frame was sent for match %d", id)
		}
		var got struct {
			Type    string `json:"type"`
			Payload struct {
				ID      int64  `json:"id"`
				Outcome string `json:"outcome"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("frame is not JSON: %v (%q)", err, raw)
		}
		if got.Type != "match.deleted" || got.Payload.ID != id || got.Payload.Outcome != want {
			t.Fatalf("frame = %s, want match.deleted for match %d with outcome %s", raw, id, want)
		}
	}
}

func TestARefusedMatchDeleteSendsNoFrame(t *testing.T) {
	f := newFixture(t)
	tap := tapEvents(t, f.hub)

	wantStatus(t, f.do(http.MethodDelete, "/matches/999999", nil), http.StatusNotFound)

	select {
	case raw := <-tap.frames:
		t.Fatalf("frame = %s, want none for a delete that never happened", raw)
	default:
	}
}

func TestDeletingAnUnknownMatchIsNotFound(t *testing.T) {
	f := newFixture(t)
	wantStatus(t, f.do(http.MethodDelete, "/matches/999999", nil), http.StatusNotFound)
}

func TestDeletingAMatchWithMissingOrNoFilesStillRemovesTheRow(t *testing.T) {
	f := newFixture(t)
	cases := map[string]string{
		"no files":       "",
		"a missing file": filepath.Join(f.videoDir, "gone.mp4"),
	}
	for name, videoPath := range cases {
		t.Run(name, func(t *testing.T) {
			id := f.insertMatch(store.NewMatch{VideoPath: videoPath})
			if got := deleteMatchRoute(t, f, id); got != "deleted" {
				t.Fatalf("outcome = %q, want deleted", got)
			}
			if !matchIsGone(t, f, id) {
				t.Fatal("the row is still there")
			}
		})
	}
}

// Without its row a recording still on disk would be adopted as a new match at the next launch.
func TestDeletingAMatchWhoseVideoIsInUseChangesNothing(t *testing.T) {
	f := newFixture(t)
	video := f.storedFile("in-use.mp4", 3)
	thumb := f.storedFile("in-use.jpg", 1)
	id := f.insertMatch(store.NewMatch{VideoPath: video, ThumbPath: thumb})
	release := holdOpen(t, video)

	rec := f.do(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil)

	wantStatus(t, rec, http.StatusConflict)
	if got := failureMessage(t, rec); got != undeletableMessage {
		t.Fatalf("message = %q", got)
	}
	if row, err := f.db.FindMatch(context.Background(), id); err != nil || row.VideoPath != video {
		t.Fatalf("row = %+v, err = %v, want it still pointing at its video", row, err)
	}
	if !fileExists(video) || !fileExists(thumb) {
		t.Fatal("a refused delete removed a file")
	}

	release()
	deleteMatchRoute(t, f, id)
	if !matchIsGone(t, f, id) || fileExists(video) || fileExists(thumb) {
		t.Fatal("the delete didn't go through once the file was free")
	}
}

func TestDeletingAMatchUnlinksThePathsReadUnderTheLock(t *testing.T) {
	lock := &hookedLock{}
	f := newFixture(t, func(opts *Options) { opts.Maintenance = lock })
	staleVod := f.storedFile("stale.mp4", 3)
	staleThumb := f.storedFile("stale.jpg", 1)
	movedVod := f.storedFile("moved.mp4", 3)
	movedThumb := f.storedFile("moved.jpg", 1)
	id := f.insertMatch(store.NewMatch{VideoPath: staleVod, ThumbPath: staleThumb})
	// The archiver repoints the row after the delete's probe has read the stale paths.
	lock.beforeLock = func() {
		if _, err := f.db.UpdateVideoPath(context.Background(), id, movedVod, movedThumb); err != nil {
			t.Error(err)
		}
	}

	deleteMatchRoute(t, f, id)

	if !matchIsGone(t, f, id) {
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

func TestDeletingAMatchReleasesTheMaintenanceLock(t *testing.T) {
	f := newFixture(t)
	id := f.insertMatch(store.NewMatch{VideoPath: filepath.Join(f.videoDir, "gone.mp4")})

	deleteMatchRoute(t, f, id)

	if !matchIsGone(t, f, id) {
		t.Fatal("the row is still there")
	}
	// sync.Mutex isn't reentrant, so this fails if the delete kept any hold.
	if !f.lock.TryLock() {
		t.Fatal("the delete kept the maintenance lock, which would stall the archiver and the sweeper")
	}
	f.lock.Unlock()
}

func TestDeletingAMatchLeavesAFileOutsideTheStorageRoots(t *testing.T) {
	f := newFixture(t)
	outside := writeFile(t, filepath.Join(t.TempDir(), "match-outside.mp4"), testBytes(3))
	if settings.IsUnder(outside, f.config.Get().Roots()) {
		t.Fatalf("%s is inside the storage roots, so the test proves nothing", outside)
	}
	id := f.insertMatch(store.NewMatch{VideoPath: outside})

	deleteMatchRoute(t, f, id)

	if !matchIsGone(t, f, id) {
		t.Fatal("the row is still there")
	}
	if !fileExists(outside) {
		t.Fatal("the delete removed a file outside the storage roots")
	}
}

func TestAMatchVideoIsServedThroughTheRoute(t *testing.T) {
	f := newFixture(t)
	data := testBytes(1000)
	id := matchWithVideo(f, writeFile(t, filepath.Join(f.videoDir, "a.mp4"), data))

	whole := getMatchVideo(f, id, "")
	wantStatus(t, whole, http.StatusOK)
	if got := whole.Header().Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q", got)
	}
	if got := whole.Header().Get("Content-Type"); got != "video/mp4" {
		t.Fatalf("Content-Type = %q", got)
	}
	if !bytes.Equal(whole.Body.Bytes(), data) {
		t.Fatal("the whole-file body differs")
	}

	part := getMatchVideo(f, id, "bytes=100-199")
	wantStatus(t, part, http.StatusPartialContent)
	if got := part.Header().Get("Content-Range"); got != "bytes 100-199/1000" {
		t.Fatalf("Content-Range = %q", got)
	}
	if !bytes.Equal(part.Body.Bytes(), data[100:200]) {
		t.Fatal("the ranged body differs")
	}
}

func TestAMatchVideoUnderAPreviousVideoFolderStillPlays(t *testing.T) {
	f := newFixture(t)
	data := testBytes(300)
	id := matchWithVideo(f, writeFile(t, filepath.Join(f.videoDir, "legacy.mp4"), data))
	// The video folder moved, and the old one is kept as a root for reading.
	err := f.config.Update(func(s *settings.Settings) {
		s.VideoDir = t.TempDir()
		s.PreviousVideoDirs = append(s.PreviousVideoDirs, f.videoDir)
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := getMatchVideo(f, id, "")
	wantStatus(t, rec, http.StatusOK)
	if !bytes.Equal(rec.Body.Bytes(), data) {
		t.Fatal("body differs")
	}
}

func TestAMatchVideoThatCannotBeServedIsNotFound(t *testing.T) {
	f := newFixture(t)
	outside := writeFile(t, filepath.Join(t.TempDir(), "match-outside.mp4"), testBytes(3))
	cases := []struct {
		name string
		id   int64
		// reason is part of the message, so each case is known to fail on its own check.
		reason string
	}{
		{"an unknown match", 999_999, "No match 999999"},
		{"no video path", matchWithVideo(f, ""), "pruned by retention or never recorded"},
		{"a missing file", matchWithVideo(f, filepath.Join(f.videoDir, "missing.mp4")), "file missing on disk"},
		{"a file outside the storage roots", matchWithVideo(f, outside), "outside the configured storage roots"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := getMatchVideo(f, tc.id, "")
			wantStatus(t, rec, http.StatusNotFound)
			if got := failureMessage(t, rec); !strings.Contains(got, tc.reason) {
				t.Fatalf("message = %q, want it to mention %q", got, tc.reason)
			}
		})
	}
}
