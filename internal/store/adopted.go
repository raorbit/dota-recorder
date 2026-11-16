package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// The one-time release of the rows the orphan import adopted before the adoption floors existed (see
// internal/fsm/adopted_release.go). None of these touches a file.

// FindAdoptedBefore returns the unstarred match rows the boot's orphan import adopted (gsi_only:
// nothing else writes that state into a match row) before createdBeforeMs that still hold a video,
// oldest first.
func (s *Store) FindAdoptedBefore(ctx context.Context, createdBeforeMs int64) ([]Match, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+matchColumns+` FROM matches
		WHERE record_kind = 'match' AND enrichment_state = 'gsi_only'
			AND video_path IS NOT NULL AND starred = 0 AND created_at < ?
		ORDER BY created_at ASC, id ASC`, createdBeforeMs)
	if err != nil {
		return nil, fmt.Errorf("query the adopted rows: %w", err)
	}
	defer rows.Close()

	var out []Match
	for rows.Next() {
		match, err := scanMatch(rows)
		if err != nil {
			return nil, fmt.Errorf("read an adopted row: %w", err)
		}
		out = append(out, match)
	}
	return out, rows.Err()
}

// DeleteAdopted deletes, as part of the transaction, a row the orphan import adopted, while it is still
// an unstarred gsi_only row pointing at videoPath with no markers, pauses or clips, so nothing cascades
// away with it. It reports whether it did. The file stays where it is.
func (t *Tx) DeleteAdopted(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `DELETE FROM matches
		WHERE id = ? AND video_path = ? AND starred = 0 AND enrichment_state = 'gsi_only'
			AND NOT EXISTS (SELECT 1 FROM markers WHERE match_id = ?)
			AND NOT EXISTS (SELECT 1 FROM pauses WHERE match_id = ?)
			AND NOT EXISTS (SELECT 1 FROM clips WHERE parent_match_id = ?)`, id, videoPath, id, id, id)
	if err != nil {
		return false, fmt.Errorf("delete adopted match %d: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete adopted match %d: %w", id, err)
	}
	return changed == 1, nil
}

// DropAdoptedVideo drops the video of a row the orphan import adopted, as NullVideoPath does, keeping
// the row and what hangs off it, as part of the transaction: only while it is still an unstarred
// gsi_only row pointing at videoPath and none of its clips is still to be cut from that video
// (pending or generating). It reports whether it did. The file stays where it is.
func (t *Tx) DropAdoptedVideo(ctx context.Context, id int64, videoPath string) (bool, error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE matches
		SET video_path = NULL, thumb_path = NULL, file_size_bytes = NULL
		WHERE id = ? AND video_path = ? AND starred = 0 AND enrichment_state = 'gsi_only'
			AND NOT EXISTS (SELECT 1 FROM clips WHERE parent_match_id = ?
				AND status IN ('pending', 'generating'))`, id, videoPath, id)
	if err != nil {
		return false, fmt.Errorf("drop the video of adopted match %d: %w", id, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("drop the video of adopted match %d: %w", id, err)
	}
	return changed == 1, nil
}

// HasClipBeingCut reports, as part of the transaction, whether a clip is still to be cut (pending or
// generating) from match id's video.
func (t *Tx) HasClipBeingCut(ctx context.Context, id int64) (bool, error) {
	var one int
	err := t.tx.QueryRowContext(ctx, `SELECT 1 FROM clips WHERE parent_match_id = ?
		AND status IN ('pending', 'generating') LIMIT 1`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for a clip being cut from match %d: %w", id, err)
	}
	return true, nil
}
