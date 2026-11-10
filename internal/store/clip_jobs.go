package store

import (
	"context"
	"fmt"
)

// The clip generator's queries. A clip goes pending, then generating, then ready or failed, and each
// step is a compare-and-set with its guard in the WHERE, so two workers that race on one row can't
// both win it. generation_started_at is the claim stamp: it marks which worker owns a generating row
// and when that worker began.

// FindClipsByStatus returns the clips in a status, oldest first.
func (s *Store) FindClipsByStatus(ctx context.Context, status string) ([]Clip, error) {
	return s.queryClips(ctx, `SELECT `+clipColumns+` FROM clips WHERE status = ?
		ORDER BY created_at ASC, id ASC`, status)
}

// FindStaleGeneratingClips returns the clips generating since before startedBefore (epoch millis),
// oldest first. A row with no claim stamp is judged by created_at instead: no worker can be cutting it
// with a fresh start.
func (s *Store) FindStaleGeneratingClips(ctx context.Context, startedBefore int64) ([]Clip, error) {
	return s.queryClips(ctx, `SELECT `+clipColumns+` FROM clips
		WHERE status = 'generating' AND COALESCE(generation_started_at, created_at) < ?
		ORDER BY created_at ASC, id ASC`, startedBefore)
}

// ClaimClipForGeneration flips a pending clip to generating with the claim stamp startedAt, and
// reports whether this call won it.
func (s *Store) ClaimClipForGeneration(ctx context.Context, id, startedAt int64) (bool, error) {
	return s.fencedClipUpdate(ctx, fmt.Sprintf("claim clip %d for generation", id),
		`UPDATE clips SET status = 'generating', generation_started_at = ? WHERE id = ? AND status = 'pending'`,
		startedAt, id)
}

// TouchClipGenerationStarted moves the claim stamp of a clip the caller still owns, judged by the
// stamp it claimed with, and reports whether it still owned it.
func (s *Store) TouchClipGenerationStarted(ctx context.Context, id, expectedStartedAt, startedAt int64) (bool, error) {
	return s.fencedClipUpdate(ctx, fmt.Sprintf("re-stamp the generation start of clip %d", id),
		`UPDATE clips SET generation_started_at = ?
		WHERE id = ? AND status = 'generating' AND generation_started_at = ?`,
		startedAt, id, expectedStartedAt)
}

// RependOrphanedClip puts a generating clip back to pending, clearing its outputs, but only while its
// claim stamp is missing or older than staleBefore. It reports whether this call re-pended it.
func (s *Store) RependOrphanedClip(ctx context.Context, id, staleBefore int64) (bool, error) {
	return s.fencedClipUpdate(ctx, fmt.Sprintf("re-pend orphaned clip %d", id),
		`UPDATE clips SET status = 'pending', video_path = NULL, file_size_bytes = NULL,
			thumb_path = NULL, error = NULL, generation_started_at = NULL
		WHERE id = ? AND status = 'generating'
			AND (generation_started_at IS NULL OR generation_started_at < ?)`,
		id, staleBefore)
}

// UpdateClipStatusIfGenerating writes a generating clip's outcome and returns the rows changed. Zero
// means the row is gone or no longer generating, so the caller owns nothing it just wrote.
func (s *Store) UpdateClipStatusIfGenerating(ctx context.Context, id int64, status, videoPath string, fileSizeBytes *int64, thumbPath, errorText string) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE clips
		SET status = ?, video_path = ?, file_size_bytes = ?, thumb_path = ?, error = ?
		WHERE id = ? AND status = 'generating'`,
		status, nullableString(videoPath), nullableInt64(fileSizeBytes), nullableString(thumbPath),
		nullableString(errorText), id)
	if err != nil {
		return 0, fmt.Errorf("update the status of clip %d: %w", id, err)
	}
	return result.RowsAffected()
}

func (s *Store) fencedClipUpdate(ctx context.Context, what, query string, args ...any) (bool, error) {
	result, err := s.writer.ExecContext(ctx, query, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return changed == 1, nil
}
