package clip

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func TestTheStaleCutoffOutlastsThreeFfmpegCeilings(t *testing.T) {
	// A copy, a re-encode and a thumbnail can each run to the ceiling. A cutoff any shorter would
	// re-pend a slow render still in progress and cut it a second time onto the same file.
	if staleGenerating <= 3*maxTimeout {
		t.Fatalf("staleGenerating = %v, want more than %v", staleGenerating, 3*maxTimeout)
	}
}

func TestARefusedDispatchDoesNotStopTheRestOfTheSweep(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	first := f.insertClip(parent, "pending", 1)
	second := f.insertClip(parent, "pending", 2)
	third := f.insertClip(parent, "pending", 3)
	var offered []int64
	f.svc.dispatch = func(id int64) bool {
		offered = append(offered, id)
		return id != first
	}

	f.svc.sweep(background)

	if !slices.Equal(offered, []int64{first, second, third}) {
		t.Fatalf("dispatched = %v", offered)
	}
	if status := f.clip(first).Status; status != "pending" {
		t.Fatalf("refused clip = %s, want it left pending", status)
	}
}

func TestAFullQueueLeavesTheClipPendingWithoutBlocking(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	for range queueCapacity {
		f.svc.queue <- 0
	}

	clipID, err := f.svc.CreateManual(background, parent, 30, 45, "")
	if err != nil {
		t.Fatal(err)
	}

	if status := f.clip(clipID).Status; status != "pending" {
		t.Fatalf("status = %s", status)
	}
}

func TestRunGeneratesQueuedClipsAndReturnsWhenCancelled(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	ctx, cancel := context.WithCancel(background)
	done := make(chan struct{})
	go func() {
		f.svc.Run(ctx)
		close(done)
	}()

	clipID, err := f.svc.CreateManual(background, parent, 30, 45, "")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.clip(clipID).Status != "ready" {
		if time.Now().After(deadline) {
			t.Fatalf("status = %s after 10s", f.clip(clipID).Status)
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run didn't return after cancel")
	}
}

func TestRunRependsOrphansBeforeGenerating(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))
	orphan := f.insertClip(parent, "generating", nowMillis())
	ctx, cancel := context.WithCancel(background)
	defer cancel()
	go f.svc.Run(ctx)

	deadline := time.Now().Add(10 * time.Second)
	for f.clip(orphan).Status != "pending" {
		if time.Now().After(deadline) {
			t.Fatalf("status = %s after 10s", f.clip(orphan).Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func enableAutoClip(t *testing.T, f *fixture, padding int) {
	t.Helper()
	err := f.settings.Update(func(s *settings.Settings) {
		s.AutoClipOnRampage = true
		s.ClipPaddingSeconds = padding
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRampagesArePaddedClampedAndQueuedAsAutoClips(t *testing.T) {
	f := newFixture(t)
	enableAutoClip(t, f, 8)
	parent := f.seedMatchWithVideo(intPtr(1800))
	kills := []float64{3, 8, 13, 18, 23, 500, 900, 905, 910, 915, 920}

	f.svc.AutoClipRampages(background, parent, kills, 925)

	clips, err := f.store.FindClipsByMatch(background, parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(clips) != 2 {
		t.Fatalf("clips = %+v", clips)
	}
	if c := clips[0]; c.Kind != "auto" || c.TriggerReason != "rampage" || c.StartOffsetS != 0 || c.EndOffsetS != 31 {
		t.Fatalf("first = %+v", c)
	}
	if c := clips[1]; c.StartOffsetS != 892 || c.EndOffsetS != 925 {
		t.Fatalf("second = %+v", c)
	}
}

func TestNoAutoClipIsMadeUnlessTheUserTurnedItOn(t *testing.T) {
	f := newFixture(t)
	parent := f.seedMatchWithVideo(intPtr(1800))

	f.svc.AutoClipRampages(background, parent, []float64{10, 20, 30, 40, 50}, 100)

	if clips, _ := f.store.FindClipsByMatch(background, parent); len(clips) != 0 {
		t.Fatalf("clips = %+v", clips)
	}
}

func TestAnAutoClipForAMatchWithoutVideoIsDroppedQuietly(t *testing.T) {
	f := newFixture(t)
	enableAutoClip(t, f, 8)
	parent := f.seedMatch("", intPtr(100))

	f.svc.AutoClipRampages(background, parent, []float64{10, 20, 30, 40, 50}, 100)

	if clips, _ := f.store.FindClipsByMatch(background, parent); len(clips) != 0 {
		t.Fatalf("clips = %+v", clips)
	}
}
