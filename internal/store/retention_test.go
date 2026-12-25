package store

import (
	"math"
	"slices"
	"testing"
)

func insertSweepMatch(t *testing.T, s *Store, videoPath, thumbPath string, size *int64, starred bool, playedAt int64) int64 {
	t.Helper()
	id, err := s.InsertMatch(ctx, NewMatch{
		RecordKind:      "match",
		EnrichmentState: "enriched",
		Hero:            "puck",
		PlayedAt:        &playedAt,
		VideoPath:       videoPath,
		ThumbPath:       thumbPath,
		FileSizeBytes:   size,
		Starred:         starred,
		CreatedAt:       playedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func insertSweepClip(t *testing.T, s *Store, videoPath, thumbPath string, size *int64, starred bool, createdAt int64) int64 {
	t.Helper()
	parent := insertSweepMatch(t, s, "", "", nil, false, 1_000)
	id, err := s.InsertClip(ctx, NewClip{
		ParentMatchID: parent,
		Kind:          "manual",
		EndOffsetS:    10,
		VideoPath:     videoPath,
		ThumbPath:     thumbPath,
		FileSizeBytes: size,
		Status:        "ready",
		CreatedAt:     createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if starred {
		if _, err := s.SetClipStarred(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func mustFindMatch(t *testing.T, s *Store, id int64) Match {
	t.Helper()
	m, err := s.FindMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func mustFindClip(t *testing.T, s *Store, id int64) Clip {
	t.Helper()
	c, err := s.FindClip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAClaimAcceptsAnUnstarredMatchAndChangesNothing(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\old.mp4`, `C:\vods\old.jpg`, int64Ptr(100), false, 1_000)

	claimed, err := s.ClaimMatchForSweep(ctx, id, `C:\vods\old.mp4`)
	if err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	// The row is untouched, so a process ended before the unlink leaves it whole and still swept.
	m := mustFindMatch(t, s, id)
	if m.VideoPath != `C:\vods\old.mp4` || m.ThumbPath != `C:\vods\old.jpg` || m.FileSizeBytes == nil || *m.FileSizeBytes != 100 {
		t.Fatalf("claimed row = %+v", m)
	}
}

func TestAPruneNullsASweptMatchExactlyOnce(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\old.mp4`, `C:\vods\old.jpg`, int64Ptr(100), false, 1_000)
	if _, err := s.InsertMarker(ctx, id, "kill", 10, nil, "", "gsi"); err != nil {
		t.Fatal(err)
	}

	pruned, err := s.PruneSweptMatch(ctx, id, `C:\vods\old.mp4`)
	if err != nil || !pruned {
		t.Fatalf("prune = %v, %v", pruned, err)
	}
	m := mustFindMatch(t, s, id)
	if m.VideoPath != "" || m.ThumbPath != "" || m.FileSizeBytes != nil {
		t.Fatalf("pruned row = %+v", m)
	}
	if markers, err := s.FindMarkers(ctx, id); err != nil || len(markers) != 1 {
		t.Fatalf("markers = %v, %v", markers, err)
	}
	again, err := s.PruneSweptMatch(ctx, id, `C:\vods\old.mp4`)
	if err != nil || again {
		t.Fatalf("second prune = %v, %v", again, err)
	}
}

// The star lands after the claim, so the video goes all the same. The prune then catches the row up
// to its file being gone, rather than leave a starred row pointing at nothing.
func TestARowStarredDuringTheUnlinkIsStillPruned(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\old.mp4`, `C:\vods\old.jpg`, int64Ptr(100), false, 1_000)
	if claimed, err := s.ClaimMatchForSweep(ctx, id, `C:\vods\old.mp4`); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if _, err := s.SetMatchStarred(ctx, id, true); err != nil {
		t.Fatal(err)
	}

	pruned, err := s.PruneSweptMatch(ctx, id, `C:\vods\old.mp4`)
	if err != nil || !pruned {
		t.Fatalf("prune = %v, %v", pruned, err)
	}
	m := mustFindMatch(t, s, id)
	if m.VideoPath != "" || m.ThumbPath != "" || m.FileSizeBytes != nil || !m.Starred {
		t.Fatalf("pruned row = %+v", m)
	}
}

func TestAPruneLeavesARepointedMatchAlone(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\old.mp4`, `C:\vods\old.jpg`, int64Ptr(100), false, 1_000)
	if _, err := s.UpdateVideoPath(ctx, id, `D:\archive\old.mp4`, `D:\archive\old.jpg`); err != nil {
		t.Fatal(err)
	}

	pruned, err := s.PruneSweptMatch(ctx, id, `C:\vods\old.mp4`)
	if err != nil || pruned {
		t.Fatalf("prune = %v, %v", pruned, err)
	}
	m := mustFindMatch(t, s, id)
	if m.VideoPath != `D:\archive\old.mp4` || m.ThumbPath != `D:\archive\old.jpg` || m.FileSizeBytes == nil || *m.FileSizeBytes != 100 {
		t.Fatalf("repointed row = %+v", m)
	}
}

func TestAClaimRefusesAStarredMatch(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\starred.mp4`, "", int64Ptr(100), true, 1_000)

	claimed, err := s.ClaimMatchForSweep(ctx, id, `C:\vods\starred.mp4`)
	if err != nil || claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if got := mustFindMatch(t, s, id).VideoPath; got != `C:\vods\starred.mp4` {
		t.Fatalf("video path = %q", got)
	}
}

func TestAClaimRefusesARepointedMatch(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\old.mp4`, "", int64Ptr(100), false, 1_000)
	// The archiver moved the file after the sweep read its candidates.
	if _, err := s.UpdateVideoPath(ctx, id, `D:\archive\old.mp4`, ""); err != nil {
		t.Fatal(err)
	}

	claimed, err := s.ClaimMatchForSweep(ctx, id, `C:\vods\old.mp4`)
	if err != nil || claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if got := mustFindMatch(t, s, id).VideoPath; got != `D:\archive\old.mp4` {
		t.Fatalf("video path = %q", got)
	}
}

func TestReconcilingAMissingVideoPrunesAStarredMatchToo(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\gone.mp4`, `C:\vods\gone.jpg`, int64Ptr(100), true, 1_000)

	changed, err := s.ReconcileMissingMatchVideo(ctx, id, `C:\vods\gone.mp4`)
	if err != nil || changed != 1 {
		t.Fatalf("reconcile = %d, %v", changed, err)
	}
	m := mustFindMatch(t, s, id)
	if m.VideoPath != "" || m.ThumbPath != "" || m.FileSizeBytes != nil || !m.Starred {
		t.Fatalf("reconciled row = %+v", m)
	}
}

func TestReconcilingAMissingVideoLeavesARepointedMatchAlone(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepMatch(t, s, `C:\vods\gone.mp4`, "", int64Ptr(100), false, 1_000)
	if _, err := s.UpdateVideoPath(ctx, id, `D:\archive\moved.mp4`, ""); err != nil {
		t.Fatal(err)
	}

	changed, err := s.ReconcileMissingMatchVideo(ctx, id, `C:\vods\gone.mp4`)
	if err != nil || changed != 0 {
		t.Fatalf("reconcile = %d, %v", changed, err)
	}
	if got := mustFindMatch(t, s, id).VideoPath; got != `D:\archive\moved.mp4` {
		t.Fatalf("video path = %q", got)
	}
}

func TestMatchSweepCandidatesAreUnstarredWithAVideoOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	newer := insertSweepMatch(t, s, `C:\vods\new.mp4`, "", nil, false, 2_000)
	older := insertSweepMatch(t, s, `C:\vods\old.mp4`, "", nil, false, 1_000)
	insertSweepMatch(t, s, `C:\vods\star.mp4`, "", nil, true, 500)
	insertSweepMatch(t, s, "", "", nil, false, 100)

	candidates, err := s.FindMatchSweepCandidates(ctx, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 || candidates[0].ID != older || candidates[1].ID != newer {
		t.Fatalf("candidates = %+v", candidates)
	}
}

func TestMatchSweepCandidatesPutEventGamesThenLossesThenTheOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	insert := func(lobbyType, gameMode *int, result string, starred bool, playedAt int64) int64 {
		t.Helper()
		id, err := s.InsertMatch(ctx, NewMatch{
			RecordKind: "match", EnrichmentState: "enriched", LobbyType: lobbyType, GameMode: gameMode,
			Result: result, PlayedAt: &playedAt, VideoPath: `C:\vods\a.mp4`, Starred: starred, CreatedAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	n := func(v int) *int { return &v }
	// A NULL mode, lobby or result must not split a group: only its age orders a row within one.
	win := insert(n(7), n(22), "win", false, 2_000)
	unenriched := insert(nil, nil, "", false, 1_000)
	newLoss := insert(n(7), n(22), "loss", false, 9_000)
	oldLoss := insert(n(7), n(22), "loss", false, 8_000)
	eventWin := insert(n(12), nil, "win", false, 4_000)
	eventUnknown := insert(n(12), n(19), "", false, 3_000)
	eventNewLoss := insert(n(12), n(19), "loss", false, 7_000)
	eventOldLoss := insert(nil, n(19), "loss", false, 6_000)
	insert(n(12), n(19), "loss", true, 500)

	candidates, err := s.FindMatchSweepCandidates(ctx, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, m := range candidates {
		got = append(got, m.ID)
	}
	if want := []int64{eventOldLoss, eventNewLoss, eventUnknown, eventWin, oldLoss, newLoss, unenriched, win}; !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestMatchSweepCandidatesPutRecentMatchesLastOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	insert := func(lobbyType int, result string, playedAt int64) int64 {
		t.Helper()
		id, err := s.InsertMatch(ctx, NewMatch{
			RecordKind: "match", EnrichmentState: "enriched", LobbyType: &lobbyType, Result: result,
			PlayedAt: &playedAt, VideoPath: `C:\vods\a.mp4`, CreatedAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	recentEventLoss := insert(12, "loss", 7_000)
	recentLoss := insert(7, "loss", 6_000)
	recentWin := insert(7, "win", 5_000) // at the cutoff
	oldWin := insert(7, "win", 4_999)
	oldLoss := insert(7, "loss", 4_000)

	candidates, err := s.FindMatchSweepCandidates(ctx, 5_000)
	if err != nil {
		t.Fatal(err)
	}
	var got []int64
	for _, m := range candidates {
		got = append(got, m.ID)
	}
	if want := []int64{oldLoss, oldWin, recentWin, recentLoss, recentEventLoss}; !slices.Equal(got, want) {
		t.Fatalf("candidates = %v, want %v", got, want)
	}
}

func TestAClipClaimAcceptsAnUnstarredClipAndChangesNothing(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepClip(t, s, `C:\vods\clips\old.mp4`, `C:\vods\clips\old.jpg`, int64Ptr(100), false, 1_000)

	claimed, err := s.ClaimClipForSweep(ctx, id, `C:\vods\clips\old.mp4`)
	if err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	// The row is untouched, so a crash between the claim and the unlink leaves it whole and still swept.
	c := mustFindClip(t, s, id)
	if c.VideoPath != `C:\vods\clips\old.mp4` || c.ThumbPath != `C:\vods\clips\old.jpg` || c.FileSizeBytes == nil || *c.FileSizeBytes != 100 {
		t.Fatalf("claimed clip = %+v", c)
	}
}

func TestAClipClaimRefusesAStarredClip(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepClip(t, s, `C:\vods\clips\starred.mp4`, "", int64Ptr(100), true, 1_000)

	claimed, err := s.ClaimClipForSweep(ctx, id, `C:\vods\clips\starred.mp4`)
	if err != nil || claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if got := mustFindClip(t, s, id).VideoPath; got != `C:\vods\clips\starred.mp4` {
		t.Fatalf("video path = %q", got)
	}
}

func TestAClipClaimRefusesARepointedClip(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertSweepClip(t, s, `C:\vods\clips\old.mp4`, "", int64Ptr(100), false, 1_000)
	if err := s.UpdateClipVideoPath(ctx, id, `D:\archive\clips\old.mp4`, ""); err != nil {
		t.Fatal(err)
	}

	claimed, err := s.ClaimClipForSweep(ctx, id, `C:\vods\clips\old.mp4`)
	if err != nil || claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
	if got := mustFindClip(t, s, id).VideoPath; got != `D:\archive\clips\old.mp4` {
		t.Fatalf("video path = %q", got)
	}
}

func TestClipSweepCandidatesAreUnstarredWithAFileOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	newer := insertSweepClip(t, s, `C:\vods\clips\new.mp4`, "", nil, false, 2_000)
	older := insertSweepClip(t, s, `C:\vods\clips\old.mp4`, "", nil, false, 1_000)
	insertSweepClip(t, s, `C:\vods\clips\star.mp4`, "", nil, true, 500)
	insertSweepClip(t, s, "", "", nil, false, 100)

	candidates, err := s.FindClipSweepCandidates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 || candidates[0].ID != older || candidates[1].ID != newer {
		t.Fatalf("candidates = %+v", candidates)
	}
}

// A retention pass tells the rows the one-time release may take out by AdoptedBefore, so it must pick
// out exactly the rows FindAdoptedBefore does.
func TestAdoptedBeforeAgreesWithFindAdoptedBefore(t *testing.T) {
	s := openMigratedForTest(t)
	insertAdopted(t, s, "match", "gsi_only", `C:\v\a.mp4`, false, 1_000)
	insertAdopted(t, s, "match", "gsi_only", `C:\v\b.mp4`, false, 2_000)
	insertAdopted(t, s, "match", "gsi_only", `C:\v\c.mp4`, true, 1_000)  // starred
	insertAdopted(t, s, "match", "gsi_only", "", false, 1_000)           // no video
	insertAdopted(t, s, "match", "gsi_only", `C:\v\d.mp4`, false, 5_000) // at the cutoff
	insertAdopted(t, s, "match", "pending", `C:\v\e.mp4`, false, 1_000)  // recorded
	insertAdopted(t, s, "manual", "gsi_only", `C:\v\f.mp4`, false, 1_000)

	for _, cutoff := range []int64{math.MinInt64, 1_000, 5_000, math.MaxInt64} {
		adopted, err := s.FindAdoptedBefore(ctx, cutoff)
		if err != nil {
			t.Fatal(err)
		}
		want := map[int64]bool{}
		for _, row := range adopted {
			want[row.ID] = true
		}
		all, err := s.FindAllMatches(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range all {
			if got := row.AdoptedBefore(cutoff); got != want[row.ID] {
				t.Errorf("cutoff %d: row %+v AdoptedBefore = %v, want %v", cutoff, row, got, want[row.ID])
			}
		}
	}
}
