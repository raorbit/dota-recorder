package store

import (
	"context"
	"fmt"
)

// FindMatchSweepCandidates returns the unstarred matches that still have a recording, in the order
// the retention sweep evicts them: event games before the rest, in each of those losses before the
// rest, and oldest first within that. A match with no known result isn't taken for a loss. Matches
// played at or after recentSinceMs come last of all, oldest first whatever they are, so a game just
// played is never evicted while an older one could be.
func (s *Store) FindMatchSweepCandidates(ctx context.Context, recentSinceMs int64) ([]Match, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+matchColumns+` FROM matches
		WHERE starred = 0 AND video_path IS NOT NULL
		ORDER BY CASE
				WHEN COALESCE(played_at, created_at) >= ? THEN 4
				WHEN (`+eventPredicate+`) AND result = 'loss' THEN 0
				WHEN `+eventPredicate+` THEN 1
				WHEN result = 'loss' THEN 2
				ELSE 3
			END,
			COALESCE(played_at, created_at) ASC, id ASC`, recentSinceMs)
	if err != nil {
		return nil, fmt.Errorf("query sweep candidates: %w", err)
	}
	defer rows.Close()

	var out []Match
	for rows.Next() {
		match, err := scanMatch(rows)
		if err != nil {
			return nil, fmt.Errorf("read a sweep candidate: %w", err)
		}
		out = append(out, match)
	}
	return out, rows.Err()
}

// AdoptedBefore reports whether m is one of the rows FindAdoptedBefore returns for createdBeforeMs:
// an unstarred gsi_only match row created before it that still holds a video. It is that query's
// filter for a retention pass that already has the row in hand.
func (m Match) AdoptedBefore(createdBeforeMs int64) bool {
	return m.RecordKind == "match" && m.EnrichmentState == "gsi_only" && m.VideoPath != "" &&
		!m.Starred && m.CreatedAt < createdBeforeMs
}

// ClaimMatchForSweep reports whether a match is still unstarred and still points at videoPath,
// checked in one UPDATE that changes nothing, so a star that lands after the sweep read its
// candidates always wins. The sweep deletes the video only after a claim and prunes the row with
// PruneSweptMatch only once the video is gone. Nulling the paths here would open a window where a
// process ended before the unlink leaves a pruned row over a file still on disk, which nothing would
// count or sweep again. Nothing is held across the unlink either: a delete can wait seconds on an
// archive drive spinning up, and every other writer would wait on it.
func (s *Store) ClaimMatchForSweep(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches SET video_path = video_path
		WHERE id = ? AND starred = 0 AND video_path = ?`, id, videoPath)
	if err != nil {
		return false, fmt.Errorf("claim match %d for the sweep: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim match %d for the sweep: %w", id, err)
	}
	return changed == 1, nil
}

// PruneSweptMatch nulls a swept match's paths and size once its video is deleted, keeping the row,
// and reports whether it did. It's guarded on the row still pointing at videoPath, so a repoint made
// since is never undone, but not on starred: a star that landed during the unlink stars a row whose
// file is gone all the same, and the prune catches it up.
func (s *Store) PruneSweptMatch(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches
		SET video_path = NULL, thumb_path = NULL, file_size_bytes = NULL
		WHERE id = ? AND video_path = ?`, id, videoPath)
	if err != nil {
		return false, fmt.Errorf("prune swept match %d: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("prune swept match %d: %w", id, err)
	}
	return changed == 1, nil
}

// ReconcileMissingMatchVideo prunes a match whose recording is gone from a reachable drive, starred or
// not, and returns the rows changed. It's guarded on the row still pointing at videoPath, so a repoint
// made since is never undone.
func (s *Store) ReconcileMissingMatchVideo(ctx context.Context, id int64, videoPath string) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches
		SET video_path = NULL, thumb_path = NULL, file_size_bytes = NULL
		WHERE id = ? AND video_path = ?`, id, videoPath)
	if err != nil {
		return 0, fmt.Errorf("reconcile the missing video of match %d: %w", id, err)
	}
	return result.RowsAffected()
}

// FindClipSweepCandidates returns the unstarred clips that still have a file, oldest first.
func (s *Store) FindClipSweepCandidates(ctx context.Context) ([]Clip, error) {
	return s.queryClips(ctx, `SELECT `+clipColumns+` FROM clips
		WHERE starred = 0 AND video_path IS NOT NULL
		ORDER BY created_at ASC, id ASC`)
}

// ClaimClipForSweep reports whether a clip is still unstarred and still points at videoPath, checked
// in one UPDATE that changes nothing, as ClaimMatchForSweep does. A swept clip's row is deleted after
// its file, so nulling the path here would only open a window where a crash leaves a pathless row over
// a file that still exists.
func (s *Store) ClaimClipForSweep(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE clips SET video_path = video_path
		WHERE id = ? AND starred = 0 AND video_path = ?`, id, videoPath)
	if err != nil {
		return false, fmt.Errorf("claim clip %d for the sweep: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim clip %d for the sweep: %w", id, err)
	}
	return changed == 1, nil
}
