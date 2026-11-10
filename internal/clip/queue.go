package clip

import (
	"context"
	"math"
	"time"
)

const (
	// sweepInterval spaces the sweeps that re-dispatch pending clips and heal wedged ones.
	sweepInterval = 60 * time.Second

	// staleGenerating is how long a clip may stay generating before it counts as wedged: its worker
	// died after the cut but before the status write. It has to exceed one generation's worst case,
	// a copy and a re-encode at maxTimeout each and a thumbnail at minTimeout, or a slow render still
	// in progress would be re-pended and cut a second time onto the same file. It's measured from the
	// claim, not the insert, so a clip that waited long in the queue isn't re-pended mid-render.
	staleGenerating = 120 * time.Minute
)

// Run generates queued clips one at a time until ctx is cancelled. It first re-pends the clips a
// previous run left generating, and every sweepInterval it re-dispatches pending clips, so one whose
// dispatch never ran, because the queue was full or the app quit between insert and cut, is still
// made.
func (s *Service) Run(ctx context.Context) {
	s.reconcileOrphans(ctx)

	ticker := time.NewTicker(sweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-s.queue:
			s.generate(ctx, id)
		case <-ticker.C:
			s.sweep(ctx)
		}
	}
}

// reconcileOrphans re-pends the clips left generating by a previous run, which crashed or quit
// mid-cut; the sweep only dispatches pending ones, so they would spin in the UI forever. The cutoff is
// this Service's construction, not the stale window, so even a claim from seconds before a crash is
// re-pended at once.
func (s *Service) reconcileOrphans(ctx context.Context) {
	generating, err := s.store.FindClipsByStatus(ctx, "generating")
	if err != nil {
		s.log.Warn("clip: could not look for clips orphaned by a previous run", "err", err)
		return
	}
	for _, clip := range generating {
		repended, err := s.store.RependOrphanedClip(ctx, clip.ID, s.bootMillis)
		if err != nil {
			s.log.Warn("clip: could not re-pend an orphaned clip", "clip", clip.ID, "err", err)
			continue
		}
		if repended {
			s.log.Info("clip: re-pending a clip orphaned in generating by a previous run", "clip", clip.ID)
		}
	}
}

// sweep re-pends clips wedged in generating past the stale cutoff, then dispatches every pending clip.
// The re-pend checks the status and the claim stamp in one statement, so a worker that just finished,
// or just moved its stamp, isn't knocked back to pending.
func (s *Service) sweep(ctx context.Context) {
	staleBefore := s.clock.WallMillis() - staleGenerating.Milliseconds()
	stuck, err := s.store.FindStaleGeneratingClips(ctx, staleBefore)
	if err != nil {
		s.log.Warn("clip: could not look for wedged clips", "err", err)
	}
	for _, clip := range stuck {
		repended, err := s.store.RependOrphanedClip(ctx, clip.ID, staleBefore)
		if err != nil {
			s.log.Warn("clip: could not re-pend a wedged clip", "clip", clip.ID, "err", err)
			continue
		}
		if repended {
			s.log.Info("clip: re-pending a clip wedged in generating", "clip", clip.ID, "created_at", clip.CreatedAt)
		}
	}

	pending, err := s.store.FindClipsByStatus(ctx, "pending")
	if err != nil {
		s.log.Warn("clip: could not look for pending clips", "err", err)
		return
	}
	if len(pending) > 0 {
		s.log.Debug("clip: dispatching pending clips", "count", len(pending))
	}
	for _, clip := range pending {
		// A refused dispatch leaves the clip pending for the next sweep and doesn't stop the batch.
		if !s.dispatch(clip.ID) {
			s.log.Debug("clip: queue full, left pending for the next sweep", "clip", clip.ID)
		}
	}
}

// AutoClipRampages queues a clip around each rampage among a finalized match's kills, if the user
// turned that on. killOffsetsS are the match's kill markers in video seconds and durationClampS its
// unfloored recorded length. Each span is padded by the user's padding on both sides and clamped to
// the recording. It never fails the caller: the match is already committed, so a problem is logged.
func (s *Service) AutoClipRampages(ctx context.Context, matchRowID int64, killOffsetsS []float64, durationClampS float64) {
	defer func() {
		if failure := recover(); failure != nil {
			s.log.Warn("clip: rampage auto-clip failed", "match_row", matchRowID, "panic", failure)
		}
	}()
	config := s.settings.Get()
	if !config.AutoClipOnRampage {
		return
	}
	spans := DetectRampages(killOffsetsS)
	if len(spans) == 0 {
		return
	}
	pad := float64(config.ClipPaddingSeconds)
	for _, span := range spans {
		start := clamp(span.FirstOffsetS-pad, 0, durationClampS)
		end := clamp(span.LastOffsetS+pad, 0, durationClampS)
		if _, err := s.CreateAuto(ctx, matchRowID, start, end, "rampage"); err != nil {
			s.log.Warn("clip: rampage auto-clip failed", "match_row", matchRowID, "err", err)
			return
		}
	}
	s.log.Info("clip: auto-clipped rampages", "match_row", matchRowID, "spans", len(spans))
}

func clamp(v, lower, upper float64) float64 {
	return math.Max(lower, math.Min(v, upper))
}
