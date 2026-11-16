package store

import "testing"

func insertAdopted(t *testing.T, s *Store, kind, state, videoPath string, starred bool, createdAt int64) int64 {
	t.Helper()
	var size *int64
	if videoPath != "" {
		size = int64Ptr(100)
	}
	id, err := s.InsertMatch(ctx, NewMatch{
		RecordKind:      kind,
		EnrichmentState: state,
		PlayedAt:        int64Ptr(900),
		VideoPath:       videoPath,
		FileSizeBytes:   size,
		Starred:         starred,
		CreatedAt:       createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func insertClipWithStatus(t *testing.T, s *Store, parent int64, videoPath, status string) int64 {
	t.Helper()
	id, err := s.InsertClip(ctx, NewClip{
		ParentMatchID: parent,
		Kind:          "manual",
		EndOffsetS:    5,
		VideoPath:     videoPath,
		Status:        status,
		CreatedAt:     1_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestFindAdoptedBeforeSelectsOnlyUnstarredAdoptedMatchesWithAVideoFromBeforeTheCutoff(t *testing.T) {
	s := openMigratedForTest(t)
	older := insertAdopted(t, s, "match", "gsi_only", `C:\v\a.mp4`, false, 1_000)
	adopted := insertAdopted(t, s, "match", "gsi_only", `C:\v\b.mp4`, false, 2_000)
	insertAdopted(t, s, "match", "gsi_only", `C:\v\c.mp4`, true, 1_000)  // starred
	insertAdopted(t, s, "match", "gsi_only", "", false, 1_000)           // no video
	insertAdopted(t, s, "match", "gsi_only", `C:\v\d.mp4`, false, 5_000) // at the cutoff
	insertAdopted(t, s, "match", "pending", `C:\v\e.mp4`, false, 1_000)  // recorded
	insertAdopted(t, s, "manual", "gsi_only", `C:\v\f.mp4`, false, 1_000)

	rows, err := s.FindAdoptedBefore(ctx, 5_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != older || rows[1].ID != adopted {
		t.Fatalf("rows = %+v, want %d then %d", rows, older, adopted)
	}
}

func TestDeleteAdoptedDeletesOnlyABareRowThatIsStillAdoptedUnstarredAndUnmoved(t *testing.T) {
	s := openMigratedForTest(t)
	bare := insertAdopted(t, s, "match", "gsi_only", `C:\v\a.mp4`, false, 1_000)
	starred := insertAdopted(t, s, "match", "gsi_only", `C:\v\b.mp4`, false, 1_000)
	if _, err := s.SetMatchStarred(ctx, starred, true); err != nil {
		t.Fatal(err)
	}
	moved := insertAdopted(t, s, "match", "gsi_only", `C:\v\c.mp4`, false, 1_000)
	if _, err := s.UpdateVideoPath(ctx, moved, `D:\archive\c.mp4`, ""); err != nil {
		t.Fatal(err)
	}
	recorded := insertAdopted(t, s, "match", "enriched", `C:\v\d.mp4`, false, 1_000)
	marked := insertAdopted(t, s, "match", "gsi_only", `C:\v\e.mp4`, false, 1_000)
	if _, err := s.InsertMarker(ctx, marked, "kill", 1, nil, "Kill", "gsi"); err != nil {
		t.Fatal(err)
	}
	paused := insertAdopted(t, s, "match", "gsi_only", `C:\v\f.mp4`, false, 1_000)
	if _, err := s.InsertPause(ctx, paused, 1_000, int64Ptr(2_000)); err != nil {
		t.Fatal(err)
	}
	clipped := insertAdopted(t, s, "match", "gsi_only", `C:\v\g.mp4`, false, 1_000)
	insertClipWithStatus(t, s, clipped, `C:\v\clips\g.mp4`, "ready")

	want := map[int64]bool{bare: true}
	err := s.InTx(ctx, func(tx *Tx) error {
		for id, path := range map[int64]string{
			bare: `C:\v\a.mp4`, starred: `C:\v\b.mp4`, moved: `C:\v\c.mp4`, recorded: `C:\v\d.mp4`,
			marked: `C:\v\e.mp4`, paused: `C:\v\f.mp4`, clipped: `C:\v\g.mp4`,
		} {
			deleted, err := tx.DeleteAdopted(ctx, id, path)
			if err != nil {
				return err
			}
			if deleted != want[id] {
				t.Errorf("DeleteAdopted(%d) = %v, want %v", id, deleted, want[id])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.FindMatch(ctx, bare); err != ErrNotFound {
		t.Errorf("the bare row is still there: %v", err)
	}
	for _, id := range []int64{starred, moved, recorded, marked, paused, clipped} {
		mustFindMatch(t, s, id)
	}
}

func TestDropAdoptedVideoKeepsTheRowAndItsClipsAndRefusesWhileAClipIsStillToBeCut(t *testing.T) {
	s := openMigratedForTest(t)
	clipped := insertAdopted(t, s, "match", "gsi_only", `C:\v\a.mp4`, false, 1_000)
	clipID := insertClipWithStatus(t, s, clipped, `C:\v\clips\a.mp4`, "ready")
	pending := insertAdopted(t, s, "match", "gsi_only", `C:\v\b.mp4`, false, 1_000)
	insertClipWithStatus(t, s, pending, "", "pending")
	generating := insertAdopted(t, s, "match", "gsi_only", `C:\v\c.mp4`, false, 1_000)
	insertClipWithStatus(t, s, generating, "", "generating")
	starred := insertAdopted(t, s, "match", "gsi_only", `C:\v\d.mp4`, true, 1_000)
	moved := insertAdopted(t, s, "match", "gsi_only", `C:\v\e.mp4`, false, 1_000)
	if _, err := s.UpdateVideoPath(ctx, moved, `D:\archive\e.mp4`, ""); err != nil {
		t.Fatal(err)
	}

	want := map[int64]bool{clipped: true}
	err := s.InTx(ctx, func(tx *Tx) error {
		for id, path := range map[int64]string{
			clipped: `C:\v\a.mp4`, pending: `C:\v\b.mp4`, generating: `C:\v\c.mp4`, starred: `C:\v\d.mp4`,
			moved: `C:\v\e.mp4`,
		} {
			dropped, err := tx.DropAdoptedVideo(ctx, id, path)
			if err != nil {
				return err
			}
			if dropped != want[id] {
				t.Errorf("DropAdoptedVideo(%d) = %v, want %v", id, dropped, want[id])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := mustFindMatch(t, s, clipped); got.VideoPath != "" || got.FileSizeBytes != nil {
		t.Errorf("clipped row = %+v, want its video dropped", got)
	}
	mustFindClip(t, s, clipID)
	for id, path := range map[int64]string{
		pending: `C:\v\b.mp4`, generating: `C:\v\c.mp4`, starred: `C:\v\d.mp4`, moved: `D:\archive\e.mp4`,
	} {
		if got := mustFindMatch(t, s, id); got.VideoPath != path {
			t.Errorf("row %d video = %q, want %q kept", id, got.VideoPath, path)
		}
	}
}
