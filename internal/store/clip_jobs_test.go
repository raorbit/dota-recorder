package store

import (
	"testing"
)

func insertTestClip(t *testing.T, s *Store, match int64, status string, createdAt int64) int64 {
	t.Helper()
	id, err := s.InsertClip(ctx, NewClip{
		ParentMatchID: match, Kind: "manual", StartOffsetS: 30, EndOffsetS: 45,
		Status: status, CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func clipStatus(t *testing.T, s *Store, id int64) string {
	t.Helper()
	clip, err := s.FindClip(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return clip.Status
}

func TestOnlyOneClaimOnAPendingClipWins(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestClip(t, s, insertTestMatch(t, s, "puck"), "pending", 1)

	first, err := s.ClaimClipForGeneration(ctx, id, 100)
	if err != nil || !first {
		t.Fatalf("first claim = %v, %v", first, err)
	}
	second, err := s.ClaimClipForGeneration(ctx, id, 200)
	if err != nil || second {
		t.Fatalf("second claim = %v, %v", second, err)
	}
	if got := queryInt(t, s.writer, "SELECT generation_started_at FROM clips"); got != 100 {
		t.Fatalf("generation_started_at = %d, want the first claim's stamp", got)
	}
}

func TestTheGenerationStampMovesOnlyForItsOwner(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestClip(t, s, insertTestMatch(t, s, "puck"), "pending", 1)
	if _, err := s.ClaimClipForGeneration(ctx, id, 100); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.TouchClipGenerationStarted(ctx, id, 99, 300); err != nil || ok {
		t.Fatalf("touch with the wrong stamp = %v, %v", ok, err)
	}
	if ok, err := s.TouchClipGenerationStarted(ctx, id, 100, 300); err != nil || !ok {
		t.Fatalf("touch with the owner's stamp = %v, %v", ok, err)
	}
	if got := queryInt(t, s.writer, "SELECT generation_started_at FROM clips"); got != 300 {
		t.Fatalf("generation_started_at = %d", got)
	}
}

func TestAStaleGeneratingClipIsFoundAndRepended(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	unstamped := insertTestClip(t, s, match, "generating", 10)
	stale := insertTestClip(t, s, match, "pending", 5_000)
	fresh := insertTestClip(t, s, match, "pending", 5_000)
	if _, err := s.ClaimClipForGeneration(ctx, stale, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimClipForGeneration(ctx, fresh, 2_000); err != nil {
		t.Fatal(err)
	}

	found, err := s.FindStaleGeneratingClips(ctx, 1_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].ID != unstamped || found[1].ID != stale {
		t.Fatalf("stale = %+v", found)
	}

	for _, id := range []int64{unstamped, stale} {
		if ok, err := s.RependOrphanedClip(ctx, id, 1_000); err != nil || !ok {
			t.Fatalf("repend %d = %v, %v", id, ok, err)
		}
	}
	if ok, err := s.RependOrphanedClip(ctx, fresh, 1_000); err != nil || ok {
		t.Fatalf("repend of a fresh claim = %v, %v", ok, err)
	}
	if clipStatus(t, s, stale) != "pending" || clipStatus(t, s, fresh) != "generating" {
		t.Fatalf("statuses after re-pend: stale %s, fresh %s", clipStatus(t, s, stale), clipStatus(t, s, fresh))
	}
}

func TestAFinishedClipIsNeverRepended(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertTestClip(t, s, insertTestMatch(t, s, "puck"), "ready", 1)

	if ok, err := s.RependOrphanedClip(ctx, id, 1_000_000); err != nil || ok {
		t.Fatalf("repend = %v, %v", ok, err)
	}
}

func TestTheOutcomeIsWrittenOnlyWhileGenerating(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	pending := insertTestClip(t, s, match, "pending", 1)
	generating := insertTestClip(t, s, match, "pending", 2)
	if _, err := s.ClaimClipForGeneration(ctx, generating, 100); err != nil {
		t.Fatal(err)
	}

	size := int64(64)
	if n, err := s.UpdateClipStatusIfGenerating(ctx, pending, "ready", `C:\c.mp4`, &size, "", ""); err != nil || n != 0 {
		t.Fatalf("update of a pending clip = %d, %v", n, err)
	}
	if n, err := s.UpdateClipStatusIfGenerating(ctx, generating, "ready", `C:\c.mp4`, &size, `C:\c.jpg`, ""); err != nil || n != 1 {
		t.Fatalf("update of a generating clip = %d, %v", n, err)
	}
	clip, err := s.FindClip(ctx, generating)
	if err != nil {
		t.Fatal(err)
	}
	if clip.Status != "ready" || clip.VideoPath != `C:\c.mp4` || *clip.FileSizeBytes != 64 || clip.ThumbPath != `C:\c.jpg` || clip.Error != "" {
		t.Fatalf("clip = %+v", clip)
	}
}

func TestClipsByStatusAreOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	match := insertTestMatch(t, s, "puck")
	newer := insertTestClip(t, s, match, "pending", 20)
	older := insertTestClip(t, s, match, "pending", 10)
	insertTestClip(t, s, match, "ready", 5)

	pending, err := s.FindClipsByStatus(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || pending[0].ID != older || pending[1].ID != newer {
		t.Fatalf("pending = %+v", pending)
	}
}
