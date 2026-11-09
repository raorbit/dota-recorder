package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// NewMatch is a matches row to insert. Absent strings and nil numbers are stored as NULL.
type NewMatch struct {
	DotaMatchID         *int64
	RecordKind          string // defaults to "match"
	EnrichmentState     string // defaults to "pending"
	Hero                string
	Kills               *int
	Deaths              *int
	Assists             *int
	Gpm                 *int
	Xpm                 *int
	NetWorth            *int
	LastHits            *int
	Result              string
	LobbyType           *int
	GameMode            *int
	RankTier            *int
	MmrDelta            *int
	DurationS           *int
	PlayedAt            *int64
	VideoPath           string
	ThumbPath           string
	FileSizeBytes       *int64
	Starred             bool
	CreatedAt           int64
	RecordStartedWallMs *int64
}

// Match is one row of matches.
type Match struct {
	ID int64
	NewMatch
}

const matchColumns = `id, dota_match_id, record_kind, enrichment_state, hero,
	kills, deaths, assists, gpm, xpm, net_worth, last_hits,
	result, lobby_type, game_mode, rank_tier, mmr_delta, duration_s,
	played_at, video_path, thumb_path, file_size_bytes, starred, created_at,
	record_started_wall_ms`

// InsertMatch writes a row and returns its id.
func (s *Store) InsertMatch(ctx context.Context, m NewMatch) (int64, error) {
	return insertMatch(ctx, s.writer, m)
}

// InsertMatch writes a row as part of the transaction.
func (t *Tx) InsertMatch(ctx context.Context, m NewMatch) (int64, error) {
	return insertMatch(ctx, t.tx, m)
}

func insertMatch(ctx context.Context, db dbtx, m NewMatch) (int64, error) {
	kind := m.RecordKind
	if kind == "" {
		kind = "match"
	}
	enrichment := m.EnrichmentState
	if enrichment == "" {
		enrichment = "pending"
	}
	starred := 0
	if m.Starred {
		starred = 1
	}
	result, err := db.ExecContext(ctx, `INSERT INTO matches (
			dota_match_id, record_kind, enrichment_state, hero,
			kills, deaths, assists, gpm, xpm, net_worth, last_hits,
			result, lobby_type, game_mode, rank_tier, mmr_delta, duration_s,
			record_started_wall_ms,
			played_at, video_path, thumb_path, file_size_bytes, starred, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableInt64(m.DotaMatchID), kind, enrichment, nullableString(m.Hero),
		nullableInt(m.Kills), nullableInt(m.Deaths), nullableInt(m.Assists), nullableInt(m.Gpm),
		nullableInt(m.Xpm), nullableInt(m.NetWorth), nullableInt(m.LastHits),
		nullableString(m.Result), nullableInt(m.LobbyType), nullableInt(m.GameMode), nullableInt(m.RankTier),
		nullableInt(m.MmrDelta), nullableInt(m.DurationS),
		nullableInt64(m.RecordStartedWallMs),
		nullableInt64(m.PlayedAt), nullableString(m.VideoPath), nullableString(m.ThumbPath),
		nullableInt64(m.FileSizeBytes), starred, m.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert a match: %w", err)
	}
	return result.LastInsertId()
}

// FindMatch returns one row, or ErrNotFound.
func (s *Store) FindMatch(ctx context.Context, id int64) (Match, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+matchColumns+` FROM matches WHERE id = ?`, id)
	if err != nil {
		return Match{}, fmt.Errorf("query match %d: %w", id, err)
	}
	defer rows.Close()

	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return Match{}, fmt.Errorf("query match %d: %w", id, err)
		}
		return Match{}, ErrNotFound
	}
	match, err := scanMatch(rows)
	if err != nil {
		return Match{}, fmt.Errorf("read match %d: %w", id, err)
	}
	return match, nil
}

// FindAllMatches returns every row, newest first.
func (s *Store) FindAllMatches(ctx context.Context) ([]Match, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+matchColumns+` FROM matches
		ORDER BY COALESCE(played_at, created_at) DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("query matches: %w", err)
	}
	defer rows.Close()

	var out []Match
	for rows.Next() {
		match, err := scanMatch(rows)
		if err != nil {
			return nil, fmt.Errorf("read a match: %w", err)
		}
		out = append(out, match)
	}
	return out, rows.Err()
}

func scanMatch(rows *sql.Rows) (Match, error) {
	var (
		out                                                     Match
		hero, result, videoPath, thumbPath                      sql.NullString
		dotaMatchID, kills, deaths, assists, gpm, xpm, netWorth sql.NullInt64
		lastHits, lobbyType, gameMode, rankTier, mmrDelta       sql.NullInt64
		durationS, playedAt, fileSize, recordStarted            sql.NullInt64
		starred                                                 int
	)
	err := rows.Scan(&out.ID, &dotaMatchID, &out.RecordKind, &out.EnrichmentState, &hero,
		&kills, &deaths, &assists, &gpm, &xpm, &netWorth, &lastHits,
		&result, &lobbyType, &gameMode, &rankTier, &mmrDelta, &durationS,
		&playedAt, &videoPath, &thumbPath, &fileSize, &starred, &out.CreatedAt,
		&recordStarted)
	if err != nil {
		return Match{}, err
	}
	out.DotaMatchID = int64OrNil(dotaMatchID)
	out.Hero = hero.String
	out.Kills = intOrNil(kills)
	out.Deaths = intOrNil(deaths)
	out.Assists = intOrNil(assists)
	out.Gpm = intOrNil(gpm)
	out.Xpm = intOrNil(xpm)
	out.NetWorth = intOrNil(netWorth)
	out.LastHits = intOrNil(lastHits)
	out.Result = result.String
	out.LobbyType = intOrNil(lobbyType)
	out.GameMode = intOrNil(gameMode)
	out.RankTier = intOrNil(rankTier)
	out.MmrDelta = intOrNil(mmrDelta)
	out.DurationS = intOrNil(durationS)
	out.PlayedAt = int64OrNil(playedAt)
	out.VideoPath = videoPath.String
	out.ThumbPath = thumbPath.String
	out.FileSizeBytes = int64OrNil(fileSize)
	out.Starred = starred != 0
	out.RecordStartedWallMs = int64OrNil(recordStarted)
	return out, nil
}

// UpdateVideoPath repoints a match at a file and returns the rows changed.
func (s *Store) UpdateVideoPath(ctx context.Context, id int64, videoPath, thumbPath string) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches SET video_path = ?, thumb_path = ? WHERE id = ?`,
		nullableString(videoPath), nullableString(thumbPath), id)
	if err != nil {
		return 0, fmt.Errorf("update the video path of match %d: %w", id, err)
	}
	return result.RowsAffected()
}

// Marker is one row of markers.
type Marker struct {
	ID           int64
	MatchID      int64
	Type         string
	VideoOffsetS float64
	GameClock    *int
	Label        string
	Source       string
}

// InsertMarker writes a marker and returns its id. A blank source means a live GSI marker.
func (s *Store) InsertMarker(ctx context.Context, matchID int64, kind string, videoOffsetS float64, gameClock *int, label, source string) (int64, error) {
	return insertMarker(ctx, s.writer, matchID, kind, videoOffsetS, gameClock, label, source)
}

// InsertMarker writes a marker as part of the transaction.
func (t *Tx) InsertMarker(ctx context.Context, matchID int64, kind string, videoOffsetS float64, gameClock *int, label, source string) (int64, error) {
	return insertMarker(ctx, t.tx, matchID, kind, videoOffsetS, gameClock, label, source)
}

func insertMarker(ctx context.Context, db dbtx, matchID int64, kind string, videoOffsetS float64, gameClock *int, label, source string) (int64, error) {
	if source == "" {
		source = "gsi"
	}
	result, err := db.ExecContext(ctx, `INSERT INTO markers (match_id, type, video_offset_s, game_clock, label, source)
		VALUES (?, ?, ?, ?, ?, ?)`, matchID, kind, videoOffsetS, nullableInt(gameClock), nullableString(label), source)
	if err != nil {
		return 0, fmt.Errorf("insert a marker for match %d: %w", matchID, err)
	}
	return result.LastInsertId()
}

// FindMarkers returns a match's markers in playback order.
func (s *Store) FindMarkers(ctx context.Context, matchID int64) ([]Marker, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, match_id, type, video_offset_s, game_clock, label, source
		FROM markers WHERE match_id = ? ORDER BY video_offset_s ASC, id ASC`, matchID)
	if err != nil {
		return nil, fmt.Errorf("query markers for match %d: %w", matchID, err)
	}
	defer rows.Close()

	var out []Marker
	for rows.Next() {
		var (
			marker    Marker
			gameClock sql.NullInt64
			label     sql.NullString
		)
		if err := rows.Scan(&marker.ID, &marker.MatchID, &marker.Type, &marker.VideoOffsetS, &gameClock, &label, &marker.Source); err != nil {
			return nil, fmt.Errorf("read a marker for match %d: %w", matchID, err)
		}
		marker.GameClock = intOrNil(gameClock)
		marker.Label = label.String
		out = append(out, marker)
	}
	return out, rows.Err()
}

// Pause is one row of pauses, in wall-clock milliseconds.
type Pause struct {
	ID        int64
	MatchID   int64
	StartWall int64
	EndWall   *int64
}

// InsertPause writes a pause span and returns its id.
func (s *Store) InsertPause(ctx context.Context, matchID, startWall int64, endWall *int64) (int64, error) {
	return insertPause(ctx, s.writer, matchID, startWall, endWall)
}

// InsertPause writes a pause span as part of the transaction.
func (t *Tx) InsertPause(ctx context.Context, matchID, startWall int64, endWall *int64) (int64, error) {
	return insertPause(ctx, t.tx, matchID, startWall, endWall)
}

func insertPause(ctx context.Context, db dbtx, matchID, startWall int64, endWall *int64) (int64, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO pauses (match_id, start_wall, end_wall) VALUES (?, ?, ?)`,
		matchID, startWall, nullableInt64(endWall))
	if err != nil {
		return 0, fmt.Errorf("insert a pause for match %d: %w", matchID, err)
	}
	return result.LastInsertId()
}

// FindPauses returns a match's pause spans in time order.
func (s *Store) FindPauses(ctx context.Context, matchID int64) ([]Pause, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, match_id, start_wall, end_wall
		FROM pauses WHERE match_id = ? ORDER BY start_wall ASC, id ASC`, matchID)
	if err != nil {
		return nil, fmt.Errorf("query pauses for match %d: %w", matchID, err)
	}
	defer rows.Close()

	var out []Pause
	for rows.Next() {
		var (
			pause Pause
			end   sql.NullInt64
		)
		if err := rows.Scan(&pause.ID, &pause.MatchID, &pause.StartWall, &end); err != nil {
			return nil, fmt.Errorf("read a pause for match %d: %w", matchID, err)
		}
		pause.EndWall = int64OrNil(end)
		out = append(out, pause)
	}
	return out, rows.Err()
}

// Clip is the part of a clips row that crash recovery needs. M3 adds the rest with the clip queue.
type Clip struct {
	ID            int64
	VideoPath     string
	ThumbPath     string
	FileSizeBytes *int64
}

// FindClip returns one clip, or ErrNotFound.
func (s *Store) FindClip(ctx context.Context, id int64) (Clip, error) {
	row := s.reader.QueryRowContext(ctx, `SELECT id, video_path, thumb_path, file_size_bytes FROM clips WHERE id = ?`, id)
	clip, err := scanClip(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Clip{}, ErrNotFound
	}
	if err != nil {
		return Clip{}, fmt.Errorf("read clip %d: %w", id, err)
	}
	return clip, nil
}

// FindAllClips returns every clip.
func (s *Store) FindAllClips(ctx context.Context) ([]Clip, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, video_path, thumb_path, file_size_bytes FROM clips`)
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
		clip                 Clip
		videoPath, thumbPath sql.NullString
		size                 sql.NullInt64
	)
	if err := scan(&clip.ID, &videoPath, &thumbPath, &size); err != nil {
		return Clip{}, err
	}
	clip.VideoPath = videoPath.String
	clip.ThumbPath = thumbPath.String
	clip.FileSizeBytes = int64OrNil(size)
	return clip, nil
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
