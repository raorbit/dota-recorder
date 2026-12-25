package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const (
	// EnrichmentBatchLimit caps the rows one poll claims, so a backlog can't flood OpenDota in one tick.
	EnrichmentBatchLimit = 25

	// EnrichmentClaimLeaseMS is stamped into enrich_next_after_ms when a poll claims a row, so the next
	// poll skips it while its fetch is in flight. The enricher's outcome overwrites it, so its only
	// lasting effect is that a row whose fetch died mid-flight comes back once the lease runs out.
	EnrichmentClaimLeaseMS = 5 * 60_000
)

var (
	// ErrMatchHasNoDotaID means the row has no Dota match id, so OpenDota has nothing to look up.
	ErrMatchHasNoDotaID = errors.New("match has no dota match id")
	// ErrMatchAlreadyEnriched means the row already carries its OpenDota result.
	ErrMatchAlreadyEnriched = errors.New("match is already enriched")
)

// PendingEnrichment is what the enrichment poll dispatches on.
type PendingEnrichment struct {
	ID          int64
	DotaMatchID int64
	Attempts    int
}

// EnrichmentProgress is a row's retry bookkeeping.
type EnrichmentProgress struct {
	State       string
	Attempts    int
	NextAfterMs *int64
}

// EnrichmentUpdate is one enrichment outcome written in full. State is the state to write. mmr_delta
// is always written NULL, since no API has it.
type EnrichmentUpdate struct {
	Result      string
	LobbyType   *int
	GameMode    *int
	Gpm         *int
	Xpm         *int
	NetWorth    *int
	LastHits    *int
	RankTier    *int
	DurationS   *int
	PlayedAt    *int64
	State       string
	Attempts    int
	NextAfterMs *int64
}

// ClaimPendingEnrichment returns the pending rows with a Dota match id whose retry time has come,
// oldest first and at most EnrichmentBatchLimit, and leases them in the same transaction so a second
// poll can't pick them up while they're being fetched. It doesn't filter on the attempt count: the
// enricher decides when a row has run out of chances.
func (s *Store) ClaimPendingEnrichment(ctx context.Context, nowMs int64) ([]PendingEnrichment, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin claiming pending enrichment: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id, dota_match_id, enrich_attempts FROM matches
		WHERE enrichment_state = 'pending' AND dota_match_id IS NOT NULL
		AND (enrich_next_after_ms IS NULL OR enrich_next_after_ms <= ?)
		ORDER BY id ASC LIMIT ?`, nowMs, EnrichmentBatchLimit)
	if err != nil {
		return nil, fmt.Errorf("query pending enrichment: %w", err)
	}
	var out []PendingEnrichment
	for rows.Next() {
		var p PendingEnrichment
		if err := rows.Scan(&p.ID, &p.DotaMatchID, &p.Attempts); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a pending enrichment: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("query pending enrichment: %w", err)
	}
	rows.Close()

	if len(out) > 0 {
		args := make([]any, 0, len(out)+1)
		args = append(args, nowMs+EnrichmentClaimLeaseMS)
		for _, p := range out {
			args = append(args, p.ID)
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(out)), ", ")
		if _, err := tx.ExecContext(ctx, `UPDATE matches SET enrich_next_after_ms = ?
			WHERE enrichment_state = 'pending' AND id IN (`+placeholders+`)`, args...); err != nil {
			return nil, fmt.Errorf("lease pending enrichment: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit the enrichment claim: %w", err)
	}
	return out, nil
}

// FindEnrichmentProgress returns a row's enrichment state and retry bookkeeping, or ErrNotFound.
func (s *Store) FindEnrichmentProgress(ctx context.Context, id int64) (EnrichmentProgress, error) {
	var (
		out       EnrichmentProgress
		nextAfter sql.NullInt64
	)
	err := s.reader.QueryRowContext(ctx, `SELECT enrichment_state, enrich_attempts, enrich_next_after_ms
		FROM matches WHERE id = ?`, id).Scan(&out.State, &out.Attempts, &nextAfter)
	if errors.Is(err, sql.ErrNoRows) {
		return EnrichmentProgress{}, ErrNotFound
	}
	if err != nil {
		return EnrichmentProgress{}, fmt.Errorf("read the enrichment progress of match %d: %w", id, err)
	}
	out.NextAfterMs = int64OrNil(nextAfter)
	return out, nil
}

// ApplyEnrichment writes an outcome and its retry bookkeeping in one statement and returns the rows
// changed. duration_s and played_at belong to the recorder, which always writes real values, so a nil
// here keeps the row's value rather than blanking it.
func (s *Store) ApplyEnrichment(ctx context.Context, id int64, u EnrichmentUpdate) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches SET
		result = ?, lobby_type = ?, game_mode = ?, gpm = ?, xpm = ?, net_worth = ?,
		last_hits = ?, rank_tier = ?, mmr_delta = NULL,
		duration_s = COALESCE(?, duration_s), played_at = COALESCE(?, played_at),
		enrichment_state = ?, enrich_attempts = ?, enrich_next_after_ms = ?
		WHERE id = ?`,
		nullableString(u.Result), nullableInt(u.LobbyType), nullableInt(u.GameMode), nullableInt(u.Gpm),
		nullableInt(u.Xpm), nullableInt(u.NetWorth), nullableInt(u.LastHits), nullableInt(u.RankTier),
		nullableInt(u.DurationS), nullableInt64(u.PlayedAt),
		u.State, u.Attempts, nullableInt64(u.NextAfterMs), id)
	if err != nil {
		return 0, fmt.Errorf("apply enrichment to match %d: %w", id, err)
	}
	return result.RowsAffected()
}

// FindFailedWithoutType returns the newest failed rows, at most limit and none created before sinceMs,
// that have a Dota match id but neither a lobby nor a mode.
func (s *Store) FindFailedWithoutType(ctx context.Context, sinceMs int64, limit int) ([]PendingEnrichment, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, dota_match_id, enrich_attempts FROM matches
		WHERE enrichment_state = 'failed' AND dota_match_id IS NOT NULL
		AND lobby_type IS NULL AND game_mode IS NULL AND created_at >= ?
		ORDER BY id DESC LIMIT ?`, sinceMs, limit)
	if err != nil {
		return nil, fmt.Errorf("query failed matches without a type: %w", err)
	}
	defer rows.Close()
	var out []PendingEnrichment
	for rows.Next() {
		var p PendingEnrichment
		if err := rows.Scan(&p.ID, &p.DotaMatchID, &p.Attempts); err != nil {
			return nil, fmt.Errorf("read a failed match without a type: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetMatchType records which lobby and mode a match was, and nothing else. It's for a match OpenDota
// has but the player can't be found in; an enriched row already has both and is left alone.
func (s *Store) SetMatchType(ctx context.Context, id int64, lobbyType, gameMode *int) error {
	if _, err := s.writer.ExecContext(ctx, `UPDATE matches SET lobby_type = ?, game_mode = ?
		WHERE id = ? AND enrichment_state <> 'enriched'`,
		nullableInt(lobbyType), nullableInt(gameMode), id); err != nil {
		return fmt.Errorf("record the lobby and mode of match %d: %w", id, err)
	}
	return nil
}

// ApplyEnrichmentRetry writes only the retry bookkeeping, never a recorder column, and returns the
// rows changed. The attempt count moves by attemptsDelta in SQL so two racing dispatches can't lose a
// bump, and an enriched row is left alone so a late straggler can't send it back. A nil nextAfterMs
// makes the row due at once.
func (s *Store) ApplyEnrichmentRetry(ctx context.Context, id int64, state string, attemptsDelta int, nextAfterMs *int64) (int64, error) {
	result, err := s.writer.ExecContext(ctx, `UPDATE matches SET
		enrichment_state = ?, enrich_attempts = enrich_attempts + ?, enrich_next_after_ms = ?
		WHERE id = ? AND enrichment_state <> 'enriched'`,
		state, attemptsDelta, nullableInt64(nextAfterMs), id)
	if err != nil {
		return 0, fmt.Errorf("apply an enrichment retry to match %d: %w", id, err)
	}
	return result.RowsAffected()
}

// RequeueEnrichment puts a row back to pending with no attempts used and due now, whatever state it
// was in. It returns ErrNotFound for an unknown id, ErrMatchHasNoDotaID for a row OpenDota can't look
// up, and ErrMatchAlreadyEnriched for a row that needs nothing.
func (s *Store) RequeueEnrichment(ctx context.Context, id int64) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin requeueing match %d: %w", id, err)
	}
	defer tx.Rollback()

	var (
		state  string
		dotaID sql.NullInt64
	)
	err = tx.QueryRowContext(ctx, `SELECT enrichment_state, dota_match_id FROM matches WHERE id = ?`, id).
		Scan(&state, &dotaID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read match %d to requeue it: %w", id, err)
	}
	if !dotaID.Valid {
		return ErrMatchHasNoDotaID
	}
	if state == "enriched" {
		return ErrMatchAlreadyEnriched
	}
	if _, err := tx.ExecContext(ctx, `UPDATE matches SET
		enrichment_state = 'pending', enrich_attempts = 0, enrich_next_after_ms = NULL
		WHERE id = ?`, id); err != nil {
		return fmt.Errorf("requeue match %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit the requeue of match %d: %w", id, err)
	}
	return nil
}
