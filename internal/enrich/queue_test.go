package enrich

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

func TestAPollDispatchesTheRowIDWithItsDotaMatchID(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	id := h.insertPending(4242)

	if got := h.enricher.ProcessDue(ctx); got != 1 {
		t.Fatalf("claimed %d, want 1", got)
	}

	if got := dispatched(); len(got) != 1 || got[0] != (recordedDispatch{id, 4242}) {
		t.Fatalf("dispatched %v", got)
	}
}

func TestAPollSkipsRowsWithoutADotaMatchID(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	h.insert(store.NewMatch{RecordKind: "manual", EnrichmentState: "pending"})
	withID := h.insertPending(7)

	h.enricher.ProcessDue(ctx)

	if got := dispatched(); len(got) != 1 || got[0] != (recordedDispatch{withID, 7}) {
		t.Fatalf("dispatched %v", got)
	}
}

func TestAPollSkipsRowsThatAreNotPending(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	for i, state := range []string{"enriched", "failed", "gsi_only"} {
		h.insert(store.NewMatch{DotaMatchID: ptr(int64(10 + i)), EnrichmentState: state})
	}
	pending := h.insertPending(13)

	h.enricher.ProcessDue(ctx)

	if got := dispatched(); len(got) != 1 || got[0] != (recordedDispatch{pending, 13}) {
		t.Fatalf("dispatched %v", got)
	}
}

// 0.1.x never polled a row at the attempt cap, because it had failed it. Here such a row is in the
// slow lane and is polled whenever its retry time comes.
func TestAPollPicksUpASlowLaneRowOnlyOnceItIsDue(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	under := h.insertPending(20)
	slow := h.insertPending(21)
	due := h.now() + SlowLaneInterval.Milliseconds()
	if _, err := h.store.ApplyEnrichmentRetry(ctx, slow, "pending", MaxFastAttempts, &due); err != nil {
		t.Fatal(err)
	}

	h.enricher.ProcessDue(ctx)
	if got := dispatched(); len(got) != 1 || got[0].rowID != under {
		t.Fatalf("dispatched %v, want only the fast lane row", got)
	}

	h.advance(SlowLaneInterval.Milliseconds() - 1)
	h.enricher.ProcessDue(ctx)
	if slices.ContainsFunc(dispatched(), func(d recordedDispatch) bool { return d.rowID == slow }) {
		t.Fatal("the slow lane row was dispatched before it was due")
	}

	h.advance(1)
	h.enricher.ProcessDue(ctx)
	if !slices.ContainsFunc(dispatched(), func(d recordedDispatch) bool { return d.rowID == slow }) {
		t.Fatalf("dispatched %v, want the slow lane row once due", dispatched())
	}
}

func TestAPollSkipsRowsStillBackingOff(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	ready := h.insertPending(30)
	backedOff := h.insertPending(31)
	later := h.now() + 10*60_000
	if _, err := h.store.ApplyEnrichmentRetry(ctx, backedOff, "pending", 1, &later); err != nil {
		t.Fatal(err)
	}

	h.enricher.ProcessDue(ctx)

	if got := dispatched(); len(got) != 1 || got[0].rowID != ready {
		t.Fatalf("dispatched %v", got)
	}
}

func TestAPollTakesAtMostTwentyFiveRows(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	for i := range 40 {
		h.insertPending(int64(1000 + i))
	}

	h.enricher.ProcessDue(ctx)

	if got := len(dispatched()); got != 25 {
		t.Fatalf("dispatched %d, want 25", got)
	}
}

func TestASecondPollDoesNotRedispatchAClaimedRow(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	h.insertPending(5555)

	h.enricher.ProcessDue(ctx)
	// The recorder writes nothing back, so only the claim lease can stop a second dispatch.
	h.enricher.ProcessDue(ctx)

	if got := len(dispatched()); got != 1 {
		t.Fatalf("dispatched %d times, want 1", got)
	}
}

func TestAClaimedRowComesBackOnceItsLeaseRunsOut(t *testing.T) {
	h := newHarness(t)
	dispatched := h.recordDispatches()
	id := h.insertPending(5556)

	h.enricher.ProcessDue(ctx)
	h.advance(6 * 60_000)
	h.enricher.ProcessDue(ctx)

	got := dispatched()
	if len(got) != 2 || got[1].rowID != id {
		t.Fatalf("dispatched %v, want the row again after its lease", got)
	}
}

func TestAPollEnrichesEveryClaimedRow(t *testing.T) {
	h := newHarness(t)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(ourAccount, 0))))
	var ids []int64
	for i := range 5 {
		ids = append(ids, h.insertPending(int64(2000+i)))
	}

	h.enricher.ProcessDue(ctx)

	for _, id := range ids {
		h.expectState(id, "enriched")
	}
	if got := len(h.events.kinds()); got != 5 {
		t.Fatalf("published %d events, want 5", got)
	}
}

func TestRunPollsAtOnceAndAgainWhenKicked(t *testing.T) {
	h := newHarness(t)
	polled := make(chan recordedDispatch, 10)
	h.enricher.dispatch = func(_ context.Context, rowID, dotaMatchID int64) {
		polled <- recordedDispatch{rowID, dotaMatchID}
	}
	first := h.insertPending(3001)

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		h.enricher.Run(runCtx)
		close(done)
	}()

	if got := waitFor(t, polled); got.rowID != first {
		t.Fatalf("first poll dispatched %v", got)
	}
	// A just-recorded row should not wait for the minute tick.
	second := h.insertPending(3002)
	h.enricher.Kick()
	if got := waitFor(t, polled); got.rowID != second {
		t.Fatalf("kicked poll dispatched %v", got)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}

func TestKickNeverBlocks(t *testing.T) {
	h := newHarness(t)
	for range 100 {
		h.enricher.Kick()
	}
}

func TestRequeueGivesAFailedRowAFreshStartDueNow(t *testing.T) {
	h := newHarness(t)
	id := h.insertPendingWithAttempts(4001, MaxFastAttempts+20)
	if _, err := h.store.ApplyEnrichmentRetry(ctx, id, "failed", 1, nil); err != nil {
		t.Fatal(err)
	}
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(ourAccount, 0))))

	if err := h.enricher.Requeue(ctx, id); err != nil {
		t.Fatal(err)
	}

	p := h.progress(id)
	if p.State != "pending" || p.Attempts != 0 || p.NextAfterMs != nil {
		t.Fatalf("progress = %+v, want pending, 0 attempts, due now", p)
	}
	select {
	case <-h.enricher.kick:
	default:
		t.Fatal("Requeue did not kick the poll")
	}
	h.enricher.ProcessDue(ctx)
	h.expectState(id, "enriched")
}

func TestRequeueResetsAPendingRowStillBackingOff(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(4002)
	later := h.now() + SlowLaneInterval.Milliseconds()
	if _, err := h.store.ApplyEnrichmentRetry(ctx, id, "pending", MaxFastAttempts+2, &later); err != nil {
		t.Fatal(err)
	}

	if err := h.enricher.Requeue(ctx, id); err != nil {
		t.Fatal(err)
	}

	if p := h.progress(id); p.Attempts != 0 || p.NextAfterMs != nil {
		t.Fatalf("progress = %+v", p)
	}
}

func TestRequeueRefusesAnEnrichedRow(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(4003)), EnrichmentState: "enriched", Result: "win"})

	if err := h.enricher.Requeue(ctx, id); !errors.Is(err, ErrAlreadyEnriched) {
		t.Fatalf("err = %v, want ErrAlreadyEnriched", err)
	}
	h.expectState(id, "enriched")
}

func TestRequeueRefusesARowWithoutADotaMatchID(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{RecordKind: "manual", EnrichmentState: "gsi_only"})

	err := h.enricher.Requeue(ctx, id)
	if !errors.Is(err, ErrNoDotaMatchID) {
		t.Fatalf("err = %v, want ErrNoDotaMatchID", err)
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Fatal("a row without a dota match id must not read as not found")
	}
	h.expectState(id, "gsi_only")
}

func TestRequeueOfAnUnknownRowIsNotFound(t *testing.T) {
	h := newHarness(t)

	if err := h.enricher.Requeue(ctx, 999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want store.ErrNotFound", err)
	}
}

func waitFor(t *testing.T, polled <-chan recordedDispatch) recordedDispatch {
	t.Helper()
	select {
	case got := <-polled:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("no poll happened")
		return recordedDispatch{}
	}
}
