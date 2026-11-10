package store

import (
	"errors"
	"testing"
)

func insertForEnrichment(t *testing.T, s *Store, m NewMatch) int64 {
	t.Helper()
	if m.CreatedAt == 0 {
		m.CreatedAt = 1_000
	}
	id, err := s.InsertMatch(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func claimedIDs(t *testing.T, s *Store, nowMs int64) []int64 {
	t.Helper()
	claimed, err := s.ClaimPendingEnrichment(ctx, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, p := range claimed {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestClaimTakesDuePendingRowsWithADotaMatchIDOldestFirst(t *testing.T) {
	s := openMigratedForTest(t)
	const now = 1_000_000
	insertForEnrichment(t, s, NewMatch{RecordKind: "manual"})
	insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(1), EnrichmentState: "enriched"})
	insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(2), EnrichmentState: "failed"})
	insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(3), EnrichmentState: "gsi_only"})
	first := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(4)})
	backingOff := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(5)})
	later := int64(now + 1)
	if _, err := s.ApplyEnrichmentRetry(ctx, backingOff, "pending", 1, &later); err != nil {
		t.Fatal(err)
	}
	dueNow := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(6)})
	exactly := int64(now)
	if _, err := s.ApplyEnrichmentRetry(ctx, dueNow, "pending", 3, &exactly); err != nil {
		t.Fatal(err)
	}

	claimed, err := s.ClaimPendingEnrichment(ctx, now)
	if err != nil {
		t.Fatal(err)
	}

	want := []PendingEnrichment{{ID: first, DotaMatchID: 4, Attempts: 0}, {ID: dueNow, DotaMatchID: 6, Attempts: 3}}
	if len(claimed) != len(want) || claimed[0] != want[0] || claimed[1] != want[1] {
		t.Fatalf("claimed = %+v, want %+v", claimed, want)
	}
}

func TestClaimDoesNotFilterOnTheAttemptCount(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(7)})
	if _, err := s.ApplyEnrichmentRetry(ctx, id, "pending", 40, nil); err != nil {
		t.Fatal(err)
	}

	if got := claimedIDs(t, s, 1_000); len(got) != 1 || got[0] != id {
		t.Fatalf("claimed = %v", got)
	}
}

func TestClaimTakesAtMostTwentyFiveRows(t *testing.T) {
	s := openMigratedForTest(t)
	for i := range 40 {
		insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(int64(100 + i))})
	}

	if got := len(claimedIDs(t, s, 1_000)); got != EnrichmentBatchLimit {
		t.Fatalf("claimed %d, want %d", got, EnrichmentBatchLimit)
	}
}

func TestAClaimedRowIsLeasedUntilTheLeaseRunsOut(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(8)})
	const now = 10_000

	claimedIDs(t, s, now)
	progress, err := s.FindEnrichmentProgress(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if progress.NextAfterMs == nil || *progress.NextAfterMs != now+EnrichmentClaimLeaseMS {
		t.Fatalf("next_after = %v, want the lease", progress.NextAfterMs)
	}
	if got := claimedIDs(t, s, now+EnrichmentClaimLeaseMS-1); len(got) != 0 {
		t.Fatalf("claimed %v during the lease", got)
	}
	if got := claimedIDs(t, s, now+EnrichmentClaimLeaseMS); len(got) != 1 {
		t.Fatalf("claimed %v after the lease, want the row", got)
	}
}

func TestApplyEnrichmentKeepsTheRecordersDurationAndPlayedAtWhenAbsent(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(9), DurationS: intPtr(1800), PlayedAt: int64Ptr(5_000), MmrDelta: intPtr(25)})

	changed, err := s.ApplyEnrichment(ctx, id, EnrichmentUpdate{
		Result: "win", LobbyType: intPtr(7), GameMode: intPtr(22), Gpm: intPtr(400), RankTier: intPtr(74),
		State: "enriched", Attempts: 2,
	})
	if err != nil || changed != 1 {
		t.Fatalf("changed %d, err %v", changed, err)
	}

	m, err := s.FindMatch(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if m.EnrichmentState != "enriched" || m.Result != "win" || *m.LobbyType != 7 || *m.Gpm != 400 || *m.RankTier != 74 {
		t.Fatalf("match = %+v", m)
	}
	if *m.DurationS != 1800 || *m.PlayedAt != 5_000 {
		t.Fatalf("duration %d, played_at %d, want the recorder's", *m.DurationS, *m.PlayedAt)
	}
	if m.MmrDelta != nil {
		t.Fatal("mmr_delta was not cleared")
	}
	progress, _ := s.FindEnrichmentProgress(ctx, id)
	if progress.Attempts != 2 || progress.NextAfterMs != nil {
		t.Fatalf("progress = %+v", progress)
	}
}

func TestARetryAddsToTheAttemptsAndLeavesAnEnrichedRowAlone(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(10), DurationS: intPtr(1800), PlayedAt: int64Ptr(5_000)})
	due := int64(99)

	for range 3 {
		if _, err := s.ApplyEnrichmentRetry(ctx, id, "pending", 1, &due); err != nil {
			t.Fatal(err)
		}
	}
	progress, _ := s.FindEnrichmentProgress(ctx, id)
	if progress.State != "pending" || progress.Attempts != 3 || *progress.NextAfterMs != 99 {
		t.Fatalf("progress = %+v", progress)
	}
	m, _ := s.FindMatch(ctx, id)
	if *m.DurationS != 1800 || *m.PlayedAt != 5_000 {
		t.Fatal("a retry touched the recorder's columns")
	}

	enriched := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(11), EnrichmentState: "enriched"})
	changed, err := s.ApplyEnrichmentRetry(ctx, enriched, "failed", 1, nil)
	if err != nil || changed != 0 {
		t.Fatalf("changed %d, err %v, want an enriched row left alone", changed, err)
	}
}

func TestFindEnrichmentProgressOfAnUnknownRowIsNotFound(t *testing.T) {
	s := openMigratedForTest(t)

	if _, err := s.FindEnrichmentProgress(ctx, 42); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestRequeueResetsAFailedRowToPendingAndDueNow(t *testing.T) {
	s := openMigratedForTest(t)
	id := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(12)})
	if _, err := s.ApplyEnrichmentRetry(ctx, id, "failed", 30, nil); err != nil {
		t.Fatal(err)
	}

	if err := s.RequeueEnrichment(ctx, id); err != nil {
		t.Fatal(err)
	}

	progress, _ := s.FindEnrichmentProgress(ctx, id)
	if progress.State != "pending" || progress.Attempts != 0 || progress.NextAfterMs != nil {
		t.Fatalf("progress = %+v", progress)
	}
	if got := claimedIDs(t, s, 1_000); len(got) != 1 || got[0] != id {
		t.Fatalf("claimed %v, want the requeued row", got)
	}
}

func TestRequeueRefusesWhatCannotOrNeedNotBeEnriched(t *testing.T) {
	s := openMigratedForTest(t)
	manual := insertForEnrichment(t, s, NewMatch{RecordKind: "manual", EnrichmentState: "gsi_only"})
	enriched := insertForEnrichment(t, s, NewMatch{DotaMatchID: int64Ptr(13), EnrichmentState: "enriched"})

	if err := s.RequeueEnrichment(ctx, manual); !errors.Is(err, ErrMatchHasNoDotaID) {
		t.Fatalf("manual row: err = %v", err)
	}
	if err := s.RequeueEnrichment(ctx, enriched); !errors.Is(err, ErrMatchAlreadyEnriched) {
		t.Fatalf("enriched row: err = %v", err)
	}
	if err := s.RequeueEnrichment(ctx, 9_999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown row: err = %v", err)
	}
	for _, id := range []int64{manual, enriched} {
		m, _ := s.FindMatch(ctx, id)
		if m.EnrichmentState == "pending" {
			t.Fatalf("row %d was requeued", id)
		}
	}
}
