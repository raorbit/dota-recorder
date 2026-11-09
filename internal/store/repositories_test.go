package store

import (
	"reflect"
	"testing"
)

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func TestMigrationCreatesTheJournalTables(t *testing.T) {
	s := openMigratedForTest(t)

	if got := queryInt(t, s.writer, "PRAGMA user_version"); got != LatestVersion {
		t.Fatalf("user_version = %d, want %d", got, LatestVersion)
	}
	tables := rows(t, s.writer, `SELECT name FROM sqlite_master
		WHERE type = 'table' AND name IN ('recording_session', 'recording_event') ORDER BY name`)
	want := [][]any{{"recording_event"}, {"recording_session"}}
	if !reflect.DeepEqual(tables, want) {
		t.Fatalf("tables = %v", tables)
	}
}

func TestOpenUpdateAppendFindAndDeleteSession(t *testing.T) {
	s := openMigratedForTest(t)

	err := s.OpenSession(ctx, Session{
		SessionID:             "session-1",
		SurrogateID:           "surrogate-1",
		State:                 "recording",
		DotaMatchID:           int64Ptr(123),
		Hero:                  "npc_dota_hero_puck",
		RecordConfirmedWallMs: 1_000,
		RecordStartedWallMs:   1_000,
		LastFrameWallMs:       int64Ptr(1_250),
		LastGameState:         "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS",
		Kills:                 intPtr(1),
		Deaths:                intPtr(0),
		Assists:               intPtr(3),
		OpenedAt:              900,
		UpdatedAt:             1_250,
	})
	if err != nil {
		t.Fatal(err)
	}

	updated, err := s.UpdateSnapshot(ctx, "session-1", Snapshot{
		State:           "stopping",
		DotaMatchID:     int64Ptr(123),
		Hero:            "npc_dota_hero_puck",
		LastFrameWallMs: int64Ptr(2_000),
		LastGameState:   "DOTA_GAMERULES_STATE_POST_GAME",
		Kills:           intPtr(2),
		Deaths:          intPtr(1),
		Assists:         intPtr(5),
		VideoPath:       "D:/vods/puck.mp4",
		ThumbPath:       "D:/vods/puck.jpg",
		UpdatedAt:       2_100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated != 1 {
		t.Fatalf("updated = %d, want 1", updated)
	}

	first, err := s.AppendEvent(ctx, "session-1", Event{Type: "marker", WallMs: 1_500, GameClock: intPtr(300), PayloadJSON: `{"type":"kill"}`, CreatedAt: 1_501})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.AppendEvent(ctx, "session-1", Event{Type: "pause_open", WallMs: 1_750, CreatedAt: 1_751})
	if err != nil {
		t.Fatal(err)
	}
	if second <= first {
		t.Fatalf("event ids %d then %d, want increasing", first, second)
	}

	sessions, err := s.FindUnfinished(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(sessions))
	}
	got := sessions[0]
	if got.SessionID != "session-1" || got.State != "stopping" || got.VideoPath != "D:/vods/puck.mp4" ||
		got.LastGameState != "DOTA_GAMERULES_STATE_POST_GAME" || *got.Kills != 2 || *got.Deaths != 1 || *got.Assists != 5 {
		t.Fatalf("session = %+v", got)
	}

	events, err := s.FindEvents(ctx, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Type != "marker" || events[1].Type != "pause_open" {
		t.Fatalf("events = %+v", events)
	}
	if *events[0].GameClock != 300 || events[0].PayloadJSON != `{"type":"kill"}` {
		t.Fatalf("event = %+v", events[0])
	}
	if events[1].GameClock != nil || events[1].PayloadJSON != "" {
		t.Fatalf("event = %+v, want a null game clock and payload", events[1])
	}

	deleted, err := s.DeleteSession(ctx, "session-1")
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted = %d, want 1", deleted)
	}
	if sessions, _ := s.FindUnfinished(ctx); len(sessions) != 0 {
		t.Fatalf("sessions = %+v, want none", sessions)
	}
	if events, _ := s.FindEvents(ctx, "session-1"); len(events) != 0 {
		t.Fatalf("events = %+v, want the cascade to remove them", events)
	}
}

func insertTestMatch(t *testing.T, s *Store, hero string) int64 {
	t.Helper()
	id, err := s.InsertMatch(ctx, NewMatch{
		RecordKind:      "match",
		EnrichmentState: "enriched",
		Hero:            hero,
		Result:          "win",
		LobbyType:       intPtr(7),
		GameMode:        intPtr(22),
		DurationS:       intPtr(1800),
		PlayedAt:        int64Ptr(1_000),
		VideoPath:       "C:/v/" + hero + ".mp4",
		FileSizeBytes:   int64Ptr(1024),
		CreatedAt:       1_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMarkersReturnInVideoOffsetOrder(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	for _, m := range []struct {
		kind   string
		offset float64
		clock  *int
		label  string
		source string
	}{
		{"death", 120.5, intPtr(300), "first blood", "gsi"},
		{"kill", 30.0, intPtr(90), "", "gsi"},
		{"roshan", 75.25, nil, "rosh", "replay"},
	} {
		if _, err := s.InsertMarker(ctx, match, m.kind, m.offset, m.clock, m.label, m.source); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.FindMarkers(ctx, match)
	if err != nil {
		t.Fatal(err)
	}
	offsets := []float64{got[0].VideoOffsetS, got[1].VideoOffsetS, got[2].VideoOffsetS}
	if !reflect.DeepEqual(offsets, []float64{30, 75.25, 120.5}) {
		t.Fatalf("offsets = %v", offsets)
	}
	if *got[0].GameClock != 90 {
		t.Errorf("clock = %d", *got[0].GameClock)
	}
	if got[1].GameClock != nil {
		t.Errorf("clock = %d, want null", *got[1].GameClock)
	}
	if got[1].Source != "replay" {
		t.Errorf("source = %q", got[1].Source)
	}
	if *got[2].GameClock != 300 {
		t.Errorf("clock = %d", *got[2].GameClock)
	}
}

func TestMarkerSourceDefaultsToGsi(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")

	if _, err := s.InsertMarker(ctx, match, "kill", 1, nil, "", ""); err != nil {
		t.Fatal(err)
	}

	got, err := s.FindMarkers(ctx, match)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Source != "gsi" {
		t.Fatalf("source = %q", got[0].Source)
	}
}

func TestMarkersAreScopedToTheirMatch(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	other := insertTestMatch(t, s, "lina")
	for _, id := range []int64{match, other} {
		if _, err := s.InsertMarker(ctx, id, "kill", 10, intPtr(30), "", "gsi"); err != nil {
			t.Fatal(err)
		}
	}

	for _, id := range []int64{match, other} {
		got, err := s.FindMarkers(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Fatalf("match %d has %d markers, want 1", id, len(got))
		}
	}
}

func TestPausesReturnChronologically(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	if _, err := s.InsertPause(ctx, match, 3_000, int64Ptr(4_000)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertPause(ctx, match, 1_000, int64Ptr(2_000)); err != nil {
		t.Fatal(err)
	}

	got, err := s.FindPauses(ctx, match)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].StartWall != 1_000 || got[1].StartWall != 3_000 {
		t.Fatalf("pauses = %+v", got)
	}
}

func TestPauseEndWallSurvivesNull(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	if _, err := s.InsertPause(ctx, match, 5_000, nil); err != nil {
		t.Fatal(err)
	}

	got, err := s.FindPauses(ctx, match)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].EndWall != nil {
		t.Fatalf("end = %d, want null", *got[0].EndWall)
	}
}

func TestMatchRoundTripKeepsNullsAndValues(t *testing.T) {
	s := openMigratedForTest(t)

	id, err := s.InsertMatch(ctx, NewMatch{
		DotaMatchID:         int64Ptr(8_100_000_001),
		Hero:                "npc_dota_hero_puck",
		Kills:               intPtr(7),
		Deaths:              intPtr(0),
		DurationS:           intPtr(2400),
		PlayedAt:            int64Ptr(1_700),
		VideoPath:           "C:/v/a.mp4",
		ThumbPath:           "C:/v/a.jpg",
		FileSizeBytes:       int64Ptr(99),
		CreatedAt:           1_800,
		RecordStartedWallMs: int64Ptr(1_600),
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.FindMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.RecordKind != "match" || got.EnrichmentState != "pending" {
		t.Errorf("defaults = %q, %q", got.RecordKind, got.EnrichmentState)
	}
	if *got.DotaMatchID != 8_100_000_001 || got.Hero != "npc_dota_hero_puck" || *got.Kills != 7 || *got.Deaths != 0 {
		t.Errorf("match = %+v", got)
	}
	if got.Assists != nil || got.Gpm != nil || got.Result != "" {
		t.Errorf("nullable fields = %+v", got)
	}
	if *got.DurationS != 2400 || *got.PlayedAt != 1_700 || got.VideoPath != "C:/v/a.mp4" || got.ThumbPath != "C:/v/a.jpg" ||
		*got.FileSizeBytes != 99 || got.Starred || got.CreatedAt != 1_800 || *got.RecordStartedWallMs != 1_600 {
		t.Errorf("match = %+v", got)
	}
}

func TestFindMatchReportsNotFound(t *testing.T) {
	s := openMigratedForTest(t)

	if _, err := s.FindMatch(ctx, 12345); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestUpdateVideoPathRepointsTheRowAndReportsMisses(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestMatch(t, s, "puck")

	updated, err := s.UpdateVideoPath(ctx, id, "D:/moved.mp4", "D:/moved.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if updated != 1 {
		t.Fatalf("updated = %d, want 1", updated)
	}
	got, _ := s.FindMatch(ctx, id)
	if got.VideoPath != "D:/moved.mp4" || got.ThumbPath != "D:/moved.jpg" {
		t.Fatalf("match = %+v", got)
	}

	updated, err = s.UpdateVideoPath(ctx, id+1, "D:/x.mp4", "")
	if err != nil {
		t.Fatal(err)
	}
	if updated != 0 {
		t.Fatalf("updated = %d, want 0 for a missing row", updated)
	}
}

func TestFindAllMatchesIsNewestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	older := insertMatchAt(t, s, 1_000)
	newer := insertMatchAt(t, s, 2_000)

	got, err := s.FindAllMatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != newer || got[1].ID != older {
		t.Fatalf("matches = %+v", got)
	}
}

func insertMatchAt(t *testing.T, s *Store, playedAt int64) int64 {
	t.Helper()
	id, err := s.InsertMatch(ctx, NewMatch{PlayedAt: &playedAt, CreatedAt: playedAt})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestClipsCanBeFoundAndRepointed(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	res, err := s.writer.ExecContext(ctx, `INSERT INTO clips
		(parent_match_id, kind, start_offset_s, end_offset_s, video_path, file_size_bytes, created_at)
		VALUES (?, 'auto', 1, 2, 'C:/clips/a.mp4', 77, 1)`, match)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()

	clip, err := s.FindClip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if clip.VideoPath != "C:/clips/a.mp4" || *clip.FileSizeBytes != 77 || clip.ThumbPath != "" {
		t.Fatalf("clip = %+v", clip)
	}
	if err := s.UpdateClipVideoPath(ctx, id, "D:/a.mp4", "D:/a.jpg"); err != nil {
		t.Fatal(err)
	}
	clips, err := s.FindAllClips(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 1 || clips[0].VideoPath != "D:/a.mp4" || clips[0].ThumbPath != "D:/a.jpg" {
		t.Fatalf("clips = %+v", clips)
	}
	if _, err := s.FindClip(ctx, id+1); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
