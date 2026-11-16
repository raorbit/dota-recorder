package store

import (
	"context"
	"fmt"
)

// VideoPathsInUse returns, as part of the transaction, every video path a match row, a clip or a
// journaled recording holds. Read in the transaction that is about to give a file a row, it is the
// set no other writer can add to before that write commits, since the writer's transactions take the
// lock at BEGIN.
func (t *Tx) VideoPathsInUse(ctx context.Context) ([]string, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT video_path FROM matches WHERE video_path IS NOT NULL
		UNION ALL SELECT video_path FROM clips WHERE video_path IS NOT NULL
		UNION ALL SELECT video_path FROM recording_session WHERE video_path IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("query the video paths in use: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, fmt.Errorf("read a video path in use: %w", err)
		}
		out = append(out, path)
	}
	return out, rows.Err()
}
