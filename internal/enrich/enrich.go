// Package enrich fills in a recorded match from OpenDota: the result, the lobby and mode, and the
// player's stats. A recorded row starts pending; a poll claims the rows that are due, fetches each
// match, finds the user's scoreboard row and writes it, retrying with backoff while OpenDota doesn't
// have the match yet.
//
// Retries run in two lanes. The fast lane is 0.1.x's: MaxFastAttempts tries with a doubling backoff
// from a minute to a 30 minute cap, about three hours in all. A row that uses them up isn't failed, as
// 0.1.x did, because an OpenDota outage of a few hours would strand it for good. It moves to the slow
// lane and is tried every SlowLaneInterval until SlowLaneWindow after the match was created, and only
// then marked failed. A match OpenDota has but the user can't be found in fails at once in either
// lane, since trying again can't change that. Requeue gives any row a fresh start on demand.
package enrich

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// MaxFastAttempts is the fast lane's size. The attempt that reaches it moves the row to the slow
	// lane.
	MaxFastAttempts = 10

	// SlowLaneInterval spaces the slow lane's tries.
	SlowLaneInterval = 6 * time.Hour

	// SlowLaneWindow is how long after the match was created a row keeps being tried.
	SlowLaneWindow = 7 * 24 * time.Hour

	// sortWindow, sortLimit and sortPause bound SortFailed. A match OpenDota doesn't have is asked for
	// again on every start, so the window is what ends that, and the pause keeps the pass and the poll
	// together inside OpenDota's limit.
	sortWindow = 90 * 24 * time.Hour
	sortLimit  = 100
	sortPause  = 2 * time.Second

	backoffBase = time.Minute
	backoffCap  = 30 * time.Minute

	// pollInterval is 0.1.x's: well inside OpenDota's rate limits and under its usual lag.
	pollInterval = time.Minute

	// workers bounds the fetches in flight, for OpenDota's anonymous limit of about 60 a minute.
	workers = 2

	stateEnriched = "enriched"
	statePending  = "pending"
	stateFailed   = "failed"
)

var (
	// ErrNoDotaMatchID is Requeue's answer for a row without a Dota match id, which can't be enriched.
	ErrNoDotaMatchID = store.ErrMatchHasNoDotaID
	// ErrAlreadyEnriched is Requeue's answer for a row that is already enriched.
	ErrAlreadyEnriched = store.ErrMatchAlreadyEnriched
)

// Publisher tells the UI about what happened. The app's WebSocket hub is one.
type Publisher interface {
	Publish(kind string, payload any)
}

type noPublisher struct{}

func (noPublisher) Publish(string, any) {}

// Options wires an Enricher.
type Options struct {
	Store     *store.Store
	Settings  *settings.Store
	Publisher Publisher // optional
	Clock     clock.Source
	Logger    *slog.Logger
	// BaseURL is OpenDota's address, DefaultBaseURL when blank.
	BaseURL string
	// HTTPClient makes the requests; nil means one with a five second connect timeout. Each request is
	// bounded to ten seconds either way.
	HTTPClient *http.Client
}

// Enricher runs the enrichment poll and the per-row state machine.
type Enricher struct {
	store     *store.Store
	settings  *settings.Store
	publisher Publisher
	clock     clock.Source
	log       *slog.Logger
	source    matchSource
	heroes    heroMap

	// dispatch handles one claimed row. Tests replace it to see what a poll claims.
	dispatch func(ctx context.Context, rowID, dotaMatchID int64)

	// sortPause is the constant, except in tests.
	sortPause time.Duration

	kick       chan struct{}
	processing sync.Mutex

	warnedNullAccount atomic.Bool
}

// New returns an Enricher. Nothing runs until Run.
func New(opts Options) *Enricher {
	publisher := opts.Publisher
	if publisher == nil {
		publisher = noPublisher{}
	}
	e := &Enricher{
		store:     opts.Store,
		settings:  opts.Settings,
		publisher: publisher,
		clock:     opts.Clock,
		log:       opts.Logger,
		source:    newOpenDotaClient(opts.BaseURL, opts.HTTPClient, opts.Settings, opts.Logger),
		heroes:    loadHeroMap(),
		sortPause: sortPause,
		kick:      make(chan struct{}, 1),
	}
	e.dispatch = e.enrich
	return e
}

// Run polls at once and then a minute after each poll finishes, or sooner when kicked, until ctx ends.
func (e *Enricher) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-e.kick:
			timer.Stop()
		}
		e.ProcessDue(ctx)
		timer.Reset(pollInterval)
	}
}

// Kick asks Run to poll now rather than at the next tick. Call it when a match row has just been
// recorded. It never blocks, and kicks that arrive during a poll fold into one more poll.
func (e *Enricher) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// ProcessDue claims the rows that are due and handles each, at most workers at a time, returning once
// all are done. It reports how many it claimed.
func (e *Enricher) ProcessDue(ctx context.Context) int {
	e.processing.Lock()
	defer e.processing.Unlock()

	claimed, err := e.store.ClaimPendingEnrichment(ctx, e.clock.WallMillis())
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("enrich: could not read the pending matches", "err", err)
		}
		return 0
	}
	if len(claimed) == 0 {
		return 0
	}
	e.log.Debug("enrich: dispatching pending matches", "count", len(claimed))

	jobs := make(chan store.PendingEnrichment)
	var wg sync.WaitGroup
	for range min(workers, len(claimed)) {
		wg.Go(func() {
			for job := range jobs {
				e.dispatch(ctx, job.ID, job.DotaMatchID)
			}
		})
	}
	for _, job := range claimed {
		jobs <- job
	}
	close(jobs)
	wg.Wait()
	return len(claimed)
}

// SortFailed gives event games that failed before their type was kept a category: it asks OpenDota for
// each recent failed match without a lobby or mode and records them if it was an event game. The row
// stays failed. It runs once per start and returns when done or when ctx ends.
func (e *Enricher) SortFailed(ctx context.Context) {
	since := e.clock.WallMillis() - sortWindow.Milliseconds()
	rows, err := e.store.FindFailedWithoutType(ctx, since, sortLimit)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Warn("enrich: could not read the failed matches without a type", "err", err)
		}
		return
	}
	sorted := 0
	for i, row := range rows {
		if i > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(e.sortPause):
			}
		}
		result := e.source.fetch(ctx, row.DotaMatchID)
		if ctx.Err() != nil {
			return
		}
		if result.kind != fetchReady || !result.match.isEventGame() {
			continue
		}
		if err := e.store.SetMatchType(ctx, row.ID, result.match.LobbyType, result.match.GameMode); err != nil {
			e.log.Warn("enrich: could not record a failed match's type", "match_row", row.ID, "err", err)
			continue
		}
		sorted++
		// The row is still failed. This is what makes the library reload.
		e.publisher.Publish("match.enrichFailed", map[string]any{"id": row.ID})
	}
	if sorted > 0 {
		e.log.Info("enrich: sorted failed event games into their category", "count", sorted)
	}
}

// Requeue puts one row back to pending with a fresh fast lane, due now, and kicks the poll. It returns
// store.ErrNotFound for an unknown id, ErrNoDotaMatchID for a row that can't be enriched and
// ErrAlreadyEnriched for one that needs nothing.
func (e *Enricher) Requeue(ctx context.Context, matchRowID int64) error {
	if err := e.store.RequeueEnrichment(ctx, matchRowID); err != nil {
		return err
	}
	e.log.Info("enrich: match requeued for enrichment", "match_row", matchRowID)
	e.Kick()
	return nil
}

// enrich handles one row. Any unexpected failure leaves it pending under its claim lease, so it comes
// back by itself.
func (e *Enricher) enrich(ctx context.Context, rowID, dotaMatchID int64) {
	defer func() {
		if failure := recover(); failure != nil {
			e.log.Warn("enrich: unexpected failure enriching a match", "match_row", rowID, "dota_match", dotaMatchID, "panic", failure)
		}
	}()
	if err := e.enrichRow(ctx, rowID, dotaMatchID); err != nil && ctx.Err() == nil {
		e.log.Warn("enrich: unexpected error enriching a match", "match_row", rowID, "dota_match", dotaMatchID, "err", err)
	}
}

func (e *Enricher) enrichRow(ctx context.Context, rowID, dotaMatchID int64) error {
	if ctx.Err() != nil {
		return nil
	}
	row, err := e.store.FindMatch(ctx, rowID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted since it was claimed
	}
	if err != nil {
		return err
	}
	// The poll never claims these, but a row without a Dota match id must never be fetched.
	if row.DotaMatchID == nil {
		return nil
	}
	if row.EnrichmentState == stateEnriched {
		return nil
	}

	// Without an account id nothing can be attributed, so don't spend an attempt or a request: a match
	// recorded before the user sets their id would otherwise run out of tries.
	if e.settings.Get().AccountID == nil {
		e.warnNullAccountOnce()
		return e.holdPending(ctx, rowID, 0)
	}

	result := e.source.fetch(ctx, dotaMatchID)
	if ctx.Err() != nil {
		// Shutting down. A cancelled fetch says nothing about OpenDota, so it costs no attempt.
		return nil
	}
	progress, err := e.store.FindEnrichmentProgress(ctx, rowID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	if result.kind == fetchReady {
		return e.fullEnrich(ctx, row, dotaMatchID, result.match, progress.Attempts)
	}
	return e.retryOrFail(ctx, row, progress.Attempts)
}

func (e *Enricher) fullEnrich(ctx context.Context, row store.Match, dotaMatchID int64, match *openDotaMatch, attempts int) error {
	accountID := e.settings.Get().AccountID
	if accountID == nil {
		// Cleared since the check before the fetch.
		e.warnNullAccountOnce()
		return e.holdPending(ctx, row.ID, 0)
	}

	me := e.ourPlayer(match, *accountID, row.Hero)
	if me == nil {
		if match.isEventGame() {
			// Watched rather than played, most likely. The category needs only the lobby and mode.
			if err := e.store.SetMatchType(ctx, row.ID, match.LobbyType, match.GameMode); err != nil {
				return err
			}
		}
		recordedSlug := heroSlug(row.Hero)
		if recordedSlug != "" && !e.heroes.knownSlugs[recordedSlug] {
			// The hero we recorded is newer than the bundled table, so our anonymized row hides behind an
			// id the table can't name. That gap is ours, and an update with a refreshed table heals it,
			// so hold at the capped backoff without spending an attempt.
			e.log.Info("enrich: the recorded hero is newer than the bundled hero table, holding the match until the table is refreshed",
				"match_row", row.ID, "dota_match", dotaMatchID, "hero", row.Hero)
			return e.holdPending(ctx, row.ID, MaxFastAttempts)
		}
		// Hero ids map one to one to names, so for a hero the table knows, no retry or refresh can
		// change this.
		e.log.Info("enrich: cannot attribute the match, no player matched the account id or the recorded hero",
			"match_row", row.ID, "dota_match", dotaMatchID, "account", *accountID, "hero", row.Hero)
		return e.failPermanently(ctx, row.ID)
	}

	// A Ready body only promises a duration. A null winner or slot on an early parse must not be read
	// as a confident Dire result and made final, so wait for them.
	if match.RadiantWin == nil || me.PlayerSlot == nil {
		return e.retryOrFail(ctx, row, attempts)
	}

	win := *match.RadiantWin == (*me.PlayerSlot < 128)
	result := "loss"
	if win {
		result = "win"
	}
	var playedAt *int64
	if match.StartTime != nil {
		ms := *match.StartTime * 1000
		playedAt = &ms
	}
	if _, err := e.store.ApplyEnrichment(ctx, row.ID, store.EnrichmentUpdate{
		Result:    result,
		LobbyType: match.LobbyType,
		GameMode:  match.GameMode,
		Gpm:       me.GoldPerMin,
		Xpm:       me.XpPerMin,
		NetWorth:  me.NetWorth,
		LastHits:  me.LastHits,
		RankTier:  me.RankTier,
		DurationS: match.Duration,
		PlayedAt:  playedAt,
		State:     stateEnriched,
		Attempts:  attempts,
	}); err != nil {
		return err
	}
	e.publisher.Publish("match.enriched", map[string]any{"id": row.ID, "dotaMatchId": dotaMatchID})
	e.log.Info("enrich: match enriched", "match_row", row.ID, "dota_match", dotaMatchID, "result", result)
	return nil
}

// retryOrFail spends an attempt on a fetch that found nothing usable. The fast lane backs off; past
// it the slow lane waits SlowLaneInterval, never beyond the window's end, and a miss at the end of the
// window fails the row. Only the retry columns are written, so the recorder's duration and played_at
// survive.
func (e *Enricher) retryOrFail(ctx context.Context, row store.Match, attempts int) error {
	next := attempts + 1
	now := e.clock.WallMillis()
	if next < MaxFastAttempts {
		due := now + backoff(next).Milliseconds()
		_, err := e.store.ApplyEnrichmentRetry(ctx, row.ID, statePending, 1, &due)
		return err
	}

	deadline := row.CreatedAt + SlowLaneWindow.Milliseconds()
	if now >= deadline {
		return e.failPermanently(ctx, row.ID)
	}
	due := min(now+SlowLaneInterval.Milliseconds(), deadline)
	if _, err := e.store.ApplyEnrichmentRetry(ctx, row.ID, statePending, 1, &due); err != nil {
		return err
	}
	if next == MaxFastAttempts {
		e.log.Info("enrich: OpenDota still has no data for the match, retrying every few hours",
			"match_row", row.ID, "every", SlowLaneInterval, "until", time.UnixMilli(deadline).UTC().Format(time.RFC3339))
	} else {
		e.log.Debug("enrich: slow lane retry scheduled", "match_row", row.ID, "attempts", next)
	}
	return nil
}

// holdPending keeps a row pending without spending an attempt, due after backoff(level).
func (e *Enricher) holdPending(ctx context.Context, rowID int64, level int) error {
	due := e.clock.WallMillis() + backoff(level).Milliseconds()
	_, err := e.store.ApplyEnrichmentRetry(ctx, rowID, statePending, 0, &due)
	return err
}

// failPermanently marks a row failed. The +1 keeps the counter moving forward without reading it.
func (e *Enricher) failPermanently(ctx context.Context, rowID int64) error {
	if _, err := e.store.ApplyEnrichmentRetry(ctx, rowID, stateFailed, 1, nil); err != nil {
		return err
	}
	e.publisher.Publish("match.enrichFailed", map[string]any{"id": rowID})
	e.log.Info("enrich: enrichment failed for good", "match_row", rowID)
	return nil
}

func (e *Enricher) warnNullAccountOnce() {
	if e.warnedNullAccount.CompareAndSwap(false, true) {
		e.log.Warn("enrich: no account id is set, holding matches as pending until it is; " +
			"enrichment can't attribute a result or stats without it")
	}
}

// ourPlayer finds the user's scoreboard row by account id, then by the recorded hero. OpenDota hides
// the account id of a player who keeps the default private profile, which hides the user's own row in
// most matches, so the hero join is the common case. It's trusted only when exactly one row is on that
// hero: in a mirror match, guessing would store the opponent's result as ours.
func (e *Enricher) ourPlayer(match *openDotaMatch, accountID int64, recordedHero string) *openDotaPlayer {
	for _, p := range match.Players {
		if p != nil && p.AccountID != nil && *p.AccountID == accountID {
			return p
		}
	}
	recordedSlug := heroSlug(recordedHero)
	if recordedSlug == "" {
		return nil
	}
	var found *openDotaPlayer
	count := 0
	for _, p := range match.Players {
		if p != nil && e.heroes.slugForID(p.HeroID) == recordedSlug {
			found = p
			count++
		}
	}
	if count != 1 {
		return nil
	}
	return found
}

// backoff is a minute doubled per attempt, capped at 30 minutes.
func backoff(attempts int) time.Duration {
	delay := backoffBase
	for i := 0; i < attempts && delay < backoffCap; i++ {
		delay = min(delay*2, backoffCap)
	}
	return delay
}
