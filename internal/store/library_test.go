package store

import (
	"reflect"
	"slices"
	"testing"
)

// seed is one row of the bucket fixture; every column the buckets read is spelled out.
type seed struct {
	kind, enrichment string
	lobby, mode      *int
}

type bucketFixture struct {
	store *Store

	ranked, unranked, turbo, abilityDraft, manual, clip, pending, failed, gsiOnly int64

	event, eventLobbyOnly, eventModeOnly, eventFailed int64
}

func newBucketFixture(t *testing.T) *bucketFixture {
	t.Helper()
	s := openMigratedForTest(t)
	playedAt := int64(1_000)
	insert := func(row seed) int64 {
		id, err := s.InsertMatch(ctx, NewMatch{
			RecordKind:      row.kind,
			EnrichmentState: row.enrichment,
			Hero:            "rubick",
			Result:          "win",
			LobbyType:       row.lobby,
			GameMode:        row.mode,
			PlayedAt:        &playedAt,
			CreatedAt:       1_000,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	return &bucketFixture{
		store:        s,
		ranked:       insert(seed{"match", "enriched", intPtr(7), intPtr(22)}),
		unranked:     insert(seed{"match", "enriched", intPtr(0), intPtr(22)}),
		turbo:        insert(seed{"match", "enriched", intPtr(0), intPtr(23)}),
		abilityDraft: insert(seed{"match", "enriched", intPtr(0), intPtr(18)}),
		manual:       insert(seed{"manual", "gsi_only", nil, nil}),
		clip:         insert(seed{"clip", "gsi_only", nil, nil}),
		pending:      insert(seed{"match", "pending", intPtr(0), intPtr(22)}),
		failed:       insert(seed{"match", "failed", intPtr(7), intPtr(22)}),
		gsiOnly:      insert(seed{"match", "gsi_only", intPtr(0), intPtr(22)}),

		event:          insert(seed{"match", "enriched", intPtr(12), intPtr(19)}),
		eventLobbyOnly: insert(seed{"match", "enriched", intPtr(12), intPtr(22)}),
		eventModeOnly:  insert(seed{"match", "enriched", intPtr(0), intPtr(19)}),
		eventFailed:    insert(seed{"match", "failed", intPtr(12), intPtr(19)}),
	}
}

func (f *bucketFixture) ids(t *testing.T, filter MatchFilter) []int64 {
	t.Helper()
	matches, err := f.store.FindMatches(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(matches))
	for _, match := range matches {
		ids = append(ids, match.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestEachBucketHoldsExactlyItsMatches(t *testing.T) {
	f := newBucketFixture(t)
	cases := []struct {
		bucket string
		want   []int64
	}{
		{"Ranked", []int64{f.ranked}},
		// The crux: a Turbo game whose lobby isn't 7 must not leak into Unranked, and neither must
		// an event game or a match that hasn't been enriched.
		{"Unranked", []int64{f.unranked}},
		{"Turbo", []int64{f.turbo}},
		{"AbilityDraft", []int64{f.abilityDraft}},
		// The event lobby or the event game mode alone is enough, and so is a failed enrichment.
		{"Event", []int64{f.event, f.eventLobbyOnly, f.eventModeOnly, f.eventFailed}},
		{"Manual", []int64{f.manual}},
		{"Clips", []int64{f.clip}},
		{"Unsorted", []int64{f.pending, f.failed, f.gsiOnly}},
	}
	for _, tc := range cases {
		t.Run(tc.bucket, func(t *testing.T) {
			if got := f.ids(t, MatchFilter{Bucket: tc.bucket}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestBucketNamesAreCaseInsensitive(t *testing.T) {
	f := newBucketFixture(t)
	if got := f.ids(t, MatchFilter{Bucket: " ranked "}); !reflect.DeepEqual(got, []int64{f.ranked}) {
		t.Fatalf("ids = %v", got)
	}
}

func TestEachCountEqualsTheLengthOfItsList(t *testing.T) {
	f := newBucketFixture(t)
	counts, err := f.store.BucketCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != len(buckets) {
		t.Fatalf("counts = %v, want a key per bucket", counts)
	}
	for _, b := range buckets {
		if listed := len(f.ids(t, MatchFilter{Bucket: b.key})); counts[b.key] != listed {
			t.Errorf("count for %s = %d, its list has %d", b.key, counts[b.key], listed)
		}
	}
}

func TestAnUnknownBucketIsEmptyRatherThanEverything(t *testing.T) {
	f := newBucketFixture(t)
	if got := f.ids(t, MatchFilter{Bucket: "NoSuchBucket"}); len(got) != 0 {
		t.Fatalf("ids = %v, want none", got)
	}
}

func TestResultAndHeroFiltersNarrowABucket(t *testing.T) {
	f := newBucketFixture(t)
	if got := f.ids(t, MatchFilter{Bucket: "Ranked", Result: "win", Query: "RUBI"}); !reflect.DeepEqual(got, []int64{f.ranked}) {
		t.Fatalf("ids = %v", got)
	}
	if got := f.ids(t, MatchFilter{Bucket: "Ranked", Result: "loss"}); len(got) != 0 {
		t.Fatalf("a loss filter returned %v", got)
	}
	if got := f.ids(t, MatchFilter{Bucket: "Ranked", Query: "puck"}); len(got) != 0 {
		t.Fatalf("a hero filter returned %v", got)
	}
}

func TestDateBoundsAreInclusiveAndUseCreatedAtWhenNeverPlayed(t *testing.T) {
	s := openMigratedForTest(t)
	playedAt := int64(5_000)
	played, err := s.InsertMatch(ctx, NewMatch{PlayedAt: &playedAt, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	unplayed, err := s.InsertMatch(ctx, NewMatch{CreatedAt: 7_000})
	if err != nil {
		t.Fatal(err)
	}
	f := &bucketFixture{store: s}

	cases := []struct {
		name     string
		from, to *int64
		want     []int64
	}{
		{"both", int64Ptr(5_000), int64Ptr(7_000), []int64{played, unplayed}},
		{"from excludes the older", int64Ptr(5_001), nil, []int64{unplayed}},
		{"to excludes the newer", nil, int64Ptr(6_999), []int64{played}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := f.ids(t, MatchFilter{From: tc.from, To: tc.to}); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchesAreListedNewestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	older, newer := int64(1_000), int64(2_000)
	first, _ := s.InsertMatch(ctx, NewMatch{PlayedAt: &older, CreatedAt: older})
	second, _ := s.InsertMatch(ctx, NewMatch{PlayedAt: &newer, CreatedAt: newer})
	tied, _ := s.InsertMatch(ctx, NewMatch{PlayedAt: &newer, CreatedAt: newer})

	matches, err := s.FindMatches(ctx, MatchFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, match := range matches {
		got = append(got, match.ID)
	}
	if want := []int64{tied, second, first}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
}

func TestStarringAMatchPersistsAndReportsTheRow(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestMatch(t, s, "puck")

	updated, err := s.SetMatchStarred(ctx, id, true)
	if err != nil || updated != 1 {
		t.Fatalf("updated = %d, err = %v", updated, err)
	}
	match, err := s.FindMatch(ctx, id)
	if err != nil || !match.Starred {
		t.Fatalf("match = %+v, err = %v", match, err)
	}
	if updated, err := s.SetMatchStarred(ctx, id+1, true); err != nil || updated != 0 {
		t.Fatalf("an unknown id: updated = %d, err = %v", updated, err)
	}
}

func TestDeletingAMatchCascadesToItsMarkersPausesAndClips(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestMatch(t, s, "puck")
	if _, err := s.InsertMarker(ctx, id, "kill", 12.5, nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertPause(ctx, id, 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertClip(ctx, NewClip{ParentMatchID: id, Kind: "manual", EndOffsetS: 5, Status: "ready", CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}

	deleted, err := s.DeleteMatch(ctx, id)
	if err != nil || deleted != 1 {
		t.Fatalf("deleted = %d, err = %v", deleted, err)
	}
	markers, _ := s.FindMarkers(ctx, id)
	pauses, _ := s.FindPauses(ctx, id)
	clips, _ := s.FindClipsByMatch(ctx, id)
	if len(markers)+len(pauses)+len(clips) != 0 {
		t.Fatalf("left behind: %v, %v, %v", markers, pauses, clips)
	}
}

func TestNullingAVideoKeepsTheRowAndClearsItsFiles(t *testing.T) {
	s := openMigratedForTest(t)
	size := int64(99)
	id, err := s.InsertMatch(ctx, NewMatch{Hero: "puck", VideoPath: "C:/a.mp4", ThumbPath: "C:/a.jpg", FileSizeBytes: &size, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}

	if updated, err := s.NullVideoPath(ctx, id); err != nil || updated != 1 {
		t.Fatalf("updated = %d, err = %v", updated, err)
	}
	match, err := s.FindMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if match.Hero != "puck" || match.VideoPath != "" || match.ThumbPath != "" || match.FileSizeBytes != nil {
		t.Fatalf("match = %+v", match)
	}
}

func TestSettingAVideosFileSizeChangesOnlyTheRowOfThatFile(t *testing.T) {
	s := openMigratedForTest(t)
	early, other := int64(90), int64(7)
	id, err := s.InsertMatch(ctx, NewMatch{Hero: "puck", VideoPath: "C:/a.mp4", FileSizeBytes: &early, CreatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	unsized, err := s.InsertMatch(ctx, NewMatch{Hero: "lina", VideoPath: "C:/b.mp4", CreatedAt: 2})
	if err != nil {
		t.Fatal(err)
	}
	bystander, err := s.InsertMatch(ctx, NewMatch{Hero: "zeus", VideoPath: "C:/c.mp4", FileSizeBytes: &other, CreatedAt: 3})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		path string
		size int64
		want int64
	}{
		{"C:/a.mp4", 99, 1},
		{"C:/a.mp4", 99, 0}, // already that size
		{"C:/b.mp4", 5, 1},  // a row with no size yet
		{"C:/nowhere.mp4", 1, 0},
	} {
		if updated, err := s.SetVideoFileSize(ctx, tc.path, tc.size); err != nil || updated != tc.want {
			t.Fatalf("%s to %d: updated = %d, err = %v, want %d", tc.path, tc.size, updated, err, tc.want)
		}
	}
	for row, want := range map[int64]int64{id: 99, unsized: 5, bystander: 7} {
		match, err := s.FindMatch(ctx, row)
		if err != nil || match.FileSizeBytes == nil || *match.FileSizeBytes != want {
			t.Fatalf("match %d = %+v, err = %v, want %d bytes", row, match, err, want)
		}
	}
}

func insertClip(t *testing.T, s *Store, c NewClip) int64 {
	t.Helper()
	if c.Kind == "" {
		c.Kind = "manual"
	}
	if c.Status == "" {
		c.Status = "ready"
	}
	id, err := s.InsertClip(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAClipRoundTripsEveryColumn(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	size := int64(1234)
	want := NewClip{
		ParentMatchID: match,
		Kind:          "auto",
		TriggerReason: "rampage",
		StartOffsetS:  10.5,
		EndOffsetS:    20.25,
		Label:         "the good one",
		VideoPath:     "C:/clips/a.mp4",
		ThumbPath:     "C:/clips/a.jpg",
		FileSizeBytes: &size,
		Status:        "failed",
		Error:         "ffmpeg said no",
		CreatedAt:     77,
	}
	id, err := s.InsertClip(ctx, want)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.FindClip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != id || got.Starred || !reflect.DeepEqual(got.NewClip, want) {
		t.Fatalf("clip = %+v, want %+v", got, want)
	}
}

func TestAPendingClipReadsBackWithItsOutputsBlank(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	id := insertClip(t, s, NewClip{ParentMatchID: match, EndOffsetS: 5, Status: "pending", CreatedAt: 1})

	got, err := s.FindClip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.VideoPath != "" || got.ThumbPath != "" || got.FileSizeBytes != nil || got.Error != "" || got.Label != "" || got.TriggerReason != "" {
		t.Fatalf("clip = %+v", got)
	}
}

func TestAMatchsClipsComeBackInTimelineOrder(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	other := insertTestMatch(t, s, "lina")
	late := insertClip(t, s, NewClip{ParentMatchID: match, StartOffsetS: 30, EndOffsetS: 35, CreatedAt: 1})
	early := insertClip(t, s, NewClip{ParentMatchID: match, StartOffsetS: 5, EndOffsetS: 10, CreatedAt: 2})
	insertClip(t, s, NewClip{ParentMatchID: other, StartOffsetS: 1, EndOffsetS: 2, CreatedAt: 3})

	clips, err := s.FindClipsByMatch(ctx, match)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 2 || clips[0].ID != early || clips[1].ID != late {
		t.Fatalf("clips = %+v", clips)
	}
}

func TestAllClipsAreListedNewestFirstAndCounted(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	older := insertClip(t, s, NewClip{ParentMatchID: match, EndOffsetS: 1, CreatedAt: 1})
	newer := insertClip(t, s, NewClip{ParentMatchID: match, EndOffsetS: 1, CreatedAt: 2})

	clips, err := s.FindAllClips(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 2 || clips[0].ID != newer || clips[1].ID != older {
		t.Fatalf("clips = %+v", clips)
	}
	if count, err := s.CountClips(ctx); err != nil || count != 2 {
		t.Fatalf("count = %d, err = %v", count, err)
	}
}

func TestStarringAndDeletingAClip(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	id := insertClip(t, s, NewClip{ParentMatchID: match, EndOffsetS: 1, CreatedAt: 1})

	if updated, err := s.SetClipStarred(ctx, id, true); err != nil || updated != 1 {
		t.Fatalf("updated = %d, err = %v", updated, err)
	}
	clip, err := s.FindClip(ctx, id)
	if err != nil || !clip.Starred {
		t.Fatalf("clip = %+v, err = %v", clip, err)
	}
	if updated, err := s.SetClipStarred(ctx, id+1, true); err != nil || updated != 0 {
		t.Fatalf("an unknown id: updated = %d, err = %v", updated, err)
	}
	if err := s.DeleteClip(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FindClip(ctx, id); err != ErrNotFound {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}
