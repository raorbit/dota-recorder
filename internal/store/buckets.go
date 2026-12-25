package store

import (
	"context"
	"fmt"
	"strings"
)

// bucket is a library category and the SQL that decides what's in it. The filtered list and the
// counts both use these predicates, so a badge can never disagree with the list it sits beside.
type bucket struct {
	key       string
	predicate string
}

// eventPredicate picks out a seasonal event game, such as Midway. OpenDota marks one with the event
// lobby (12), the event game mode (19), or both, so either is enough. The retention sweep evicts these
// first. It is NULL, so not true, for a match whose lobby and mode aren't known yet; an event game whose
// enrichment failed has them, so it counts.
const eventPredicate = `lobby_type = 12 OR game_mode = 19`

// buckets are not a partition. A match that hasn't been enriched only ever shows under Unsorted and
// never defaults into Unranked, and Turbo, Ability Draft and Event are carved out of Unranked.
var buckets = []bucket{
	{"Ranked", `enrichment_state = 'enriched' AND lobby_type = 7`},
	{"Unranked", `enrichment_state = 'enriched' AND record_kind = 'match'
		AND (lobby_type IS NULL OR lobby_type NOT IN (7, 12))
		AND (game_mode IS NULL OR game_mode NOT IN (23, 18, 19))`},
	{"Turbo", `game_mode = 23`},
	{"AbilityDraft", `game_mode = 18`},
	{"Event", eventPredicate},
	{"Manual", `record_kind = 'manual'`},
	{"Clips", `record_kind = 'clip'`},
	// An event game keeps its category even when the player couldn't be found in it, as in one that was
	// only watched, so it isn't unsorted.
	{"Unsorted", `record_kind = 'match' AND enrichment_state IN ('pending', 'failed', 'gsi_only')
		AND (lobby_type IS NULL OR lobby_type <> 12)
		AND (game_mode IS NULL OR game_mode <> 19)`},
}

func findBucket(key string) (bucket, bool) {
	for _, b := range buckets {
		if strings.EqualFold(b.key, strings.TrimSpace(key)) {
			return b, true
		}
	}
	return bucket{}, false
}

// MatchFilter narrows FindMatches. Every field is optional and they combine with AND.
type MatchFilter struct {
	// Bucket names a library category, in any case. One that doesn't exist matches nothing, so a
	// mistyped category looks empty rather than looking like everything.
	Bucket string
	// Result is matched exactly, for example win or loss.
	Result string
	// Query is a case-insensitive substring of the hero.
	Query string
	// From and To are inclusive bounds on when the match was played, in wall-clock milliseconds.
	From *int64
	To   *int64
}

// FindMatches returns the rows the filter selects, newest first.
func (s *Store) FindMatches(ctx context.Context, filter MatchFilter) ([]Match, error) {
	query := strings.Builder{}
	query.WriteString(`SELECT ` + matchColumns + ` FROM matches WHERE 1 = 1`)
	var args []any

	if strings.TrimSpace(filter.Bucket) != "" {
		if b, ok := findBucket(filter.Bucket); ok {
			query.WriteString(` AND (` + b.predicate + `)`)
		} else {
			query.WriteString(` AND 1 = 0`)
		}
	}
	if result := strings.TrimSpace(filter.Result); result != "" {
		query.WriteString(` AND result = ?`)
		args = append(args, result)
	}
	if search := strings.TrimSpace(filter.Query); search != "" {
		query.WriteString(` AND lower(hero) LIKE ?`)
		args = append(args, "%"+strings.ToLower(search)+"%")
	}
	if filter.From != nil {
		query.WriteString(` AND COALESCE(played_at, created_at) >= ?`)
		args = append(args, *filter.From)
	}
	if filter.To != nil {
		query.WriteString(` AND COALESCE(played_at, created_at) <= ?`)
		args = append(args, *filter.To)
	}
	query.WriteString(` ORDER BY COALESCE(played_at, created_at) DESC, id DESC`)

	rows, err := s.reader.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, fmt.Errorf("query filtered matches: %w", err)
	}
	defer rows.Close()

	var out []Match
	for rows.Next() {
		match, err := scanMatch(rows)
		if err != nil {
			return nil, fmt.Errorf("read a filtered match: %w", err)
		}
		out = append(out, match)
	}
	return out, rows.Err()
}

// BucketCounts returns the number of matches in each bucket, keyed like the ?bucket= filter. Every
// bucket is present, at 0 when it's empty.
func (s *Store) BucketCounts(ctx context.Context) (map[string]int, error) {
	counts := make(map[string]int, len(buckets))
	for _, b := range buckets {
		var count int
		if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM matches WHERE `+b.predicate).Scan(&count); err != nil {
			return nil, fmt.Errorf("count bucket %s: %w", b.key, err)
		}
		counts[b.key] = count
	}
	return counts, nil
}
