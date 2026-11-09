package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// NewClip is a clips row to insert. Absent strings and nil numbers are stored as NULL.
type NewClip struct {
	ParentMatchID int64
	Kind          string // auto or manual
	TriggerReason string
	StartOffsetS  float64
	EndOffsetS    float64
	Label         string
	VideoPath     string
	ThumbPath     string
	FileSizeBytes *int64
	Status        string // pending, generating, ready or failed
	Error         string
	CreatedAt     int64
}

// Clip is one row of clips: a stretch of a match's recording cut into its own file. A starred clip
// is exempt from the retention sweep whatever its parent match's star says.
type Clip struct {
	ID int64
	NewClip
	Starred bool
}

const clipColumns = `id, parent_match_id, kind, trigger_reason, start_offset_s, end_offset_s,
	label, video_path, thumb_path, file_size_bytes, status, error, created_at, starred`

// InsertClip writes a row and returns its id.
func (s *Store) InsertClip(ctx context.Context, c NewClip) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `INSERT INTO clips (parent_match_id, kind, trigger_reason,
			start_offset_s, end_offset_s, label, video_path, thumb_path, file_size_bytes, status, error, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ParentMatchID, c.Kind, nullableString(c.TriggerReason), c.StartOffsetS, c.EndOffsetS,
		nullableString(c.Label), nullableString(c.VideoPath), nullableString(c.ThumbPath),
		nullableInt64(c.FileSizeBytes), c.Status, nullableString(c.Error), c.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert a clip for match %d: %w", c.ParentMatchID, err)
	}
	return result.LastInsertId()
}

// FindClip returns one clip, or ErrNotFound.
func (s *Store) FindClip(ctx context.Context, id int64) (Clip, error) {
	row := s.reader.QueryRowContext(ctx, `SELECT `+clipColumns+` FROM clips WHERE id = ?`, id)
	clip, err := scanClip(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Clip{}, ErrNotFound
	}
	if err != nil {
		return Clip{}, fmt.Errorf("read clip %d: %w", id, err)
	}
	return clip, nil
}

// FindAllClips returns every clip, newest first.
func (s *Store) FindAllClips(ctx context.Context) ([]Clip, error) {
	return s.queryClips(ctx, `SELECT `+clipColumns+` FROM clips ORDER BY created_at DESC, id DESC`)
}

// FindClipsByMatch returns a match's clips in timeline order.
func (s *Store) FindClipsByMatch(ctx context.Context, matchID int64) ([]Clip, error) {
	return s.queryClips(ctx, `SELECT `+clipColumns+` FROM clips WHERE parent_match_id = ?
		ORDER BY start_offset_s ASC, id ASC`, matchID)
}

func (s *Store) queryClips(ctx context.Context, query string, args ...any) ([]Clip, error) {
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query clips: %w", err)
	}
	defer rows.Close()

	var out []Clip
	for rows.Next() {
		clip, err := scanClip(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("read a clip: %w", err)
		}
		out = append(out, clip)
	}
	return out, rows.Err()
}

func scanClip(scan func(...any) error) (Clip, error) {
	var (
		clip                                      Clip
		trigger, label, videoPath, thumbPath, msg sql.NullString
		size                                      sql.NullInt64
		starred                                   int
	)
	err := scan(&clip.ID, &clip.ParentMatchID, &clip.Kind, &trigger, &clip.StartOffsetS, &clip.EndOffsetS,
		&label, &videoPath, &thumbPath, &size, &clip.Status, &msg, &clip.CreatedAt, &starred)
	if err != nil {
		return Clip{}, err
	}
	clip.TriggerReason = trigger.String
	clip.Label = label.String
	clip.VideoPath = videoPath.String
	clip.ThumbPath = thumbPath.String
	clip.FileSizeBytes = int64OrNil(size)
	clip.Error = msg.String
	clip.Starred = starred != 0
	return clip, nil
}

// CountClips returns how many clips exist across all matches.
func (s *Store) CountClips(ctx context.Context) (int, error) {
	var count int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM clips`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count clips: %w", err)
	}
	return count, nil
}

// SetClipStarred sets a clip's star and returns the rows changed.
func (s *Store) SetClipStarred(ctx context.Context, id int64, starred bool) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE clips SET starred = ? WHERE id = ?`, boolToInt(starred), id)
	if err != nil {
		return 0, fmt.Errorf("set the star on clip %d: %w", id, err)
	}
	return result.RowsAffected()
}

// DeleteClip removes a row. Its files are the caller's to remove.
func (s *Store) DeleteClip(ctx context.Context, id int64) error {
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM clips WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete clip %d: %w", id, err)
	}
	return nil
}

// UpdateClipVideoPath repoints a clip at a file.
func (s *Store) UpdateClipVideoPath(ctx context.Context, id int64, videoPath, thumbPath string) error {
	_, err := s.writer.ExecContext(ctx, `UPDATE clips SET video_path = ?, thumb_path = ? WHERE id = ?`,
		nullableString(videoPath), nullableString(thumbPath), id)
	if err != nil {
		return fmt.Errorf("update the video path of clip %d: %w", id, err)
	}
	return nil
}
