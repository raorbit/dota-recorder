package store

import (
	"context"
	"fmt"
)

// FindMatchSweepCandidates returns the unstarred matches that still have a recording, oldest first:
// the order the retention sweep evicts in.
func (s *Store) FindMatchSweepCandidates(ctx context.Context) ([]Match, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+matchColumns+` FROM matches
		WHERE starred = 0 AND video_path IS NOT NULL
		ORDER BY COALESCE(played_at, created_at) ASC, id ASC`)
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

// ClaimMatchForSweep prunes a match the way NullVideoPath does, but only while it is still unstarred
// and still points at videoPath, and reports whether it did. Both checks sit in the one UPDATE, so a
// star that lands after the sweep read its candidates always wins.
func (s *Store) ClaimMatchForSweep(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches
		SET video_path = NULL, thumb_path = NULL, file_size_bytes = NULL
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

// RestoreSweptMatch undoes ClaimMatchForSweep after the file couldn't be deleted, so the row keeps
// pointing at its intact recording. It's unconditional: it only follows the same pass's own claim,
// under the maintenance lock.
func (s *Store) RestoreSweptMatch(ctx context.Context, id int64, videoPath, thumbPath string, fileSizeBytes *int64) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches SET video_path = ?, thumb_path = ?, file_size_bytes = ?
		WHERE id = ?`, nullableString(videoPath), nullableString(thumbPath), nullableInt64(fileSizeBytes), id)
	if err != nil {
		return 0, fmt.Errorf("restore the video path of match %d: %w", id, err)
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
// in one UPDATE that changes nothing. A swept clip's row is deleted after its file, so nulling the path
// here would only open a window where a crash leaves a pathless row over a file that still exists.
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
