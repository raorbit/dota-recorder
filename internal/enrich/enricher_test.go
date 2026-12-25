package enrich

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const rubickID = 86

func TestAReadyRadiantWinIsFullyEnrichedAndPublished(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(7654321098)
	h.answering(ready(parseFixture(t, "match_response.json")))

	h.enrich(id, 7654321098)

	row := h.row(id)
	if row.EnrichmentState != "enriched" {
		t.Fatalf("state = %q", row.EnrichmentState)
	}
	// Account 96828122 is slot 0, Radiant, and Radiant won.
	if row.Result != "win" {
		t.Fatalf("result = %q", row.Result)
	}
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"lobby_type", *row.LobbyType, 7},
		{"game_mode", *row.GameMode, 22},
		{"duration_s", *row.DurationS, 2415},
		{"played_at", *row.PlayedAt, int64(1718900000) * 1000},
		{"gpm", *row.Gpm, 412},
		{"xpm", *row.Xpm, 533},
		{"net_worth", *row.NetWorth, 18240},
		{"last_hits", *row.LastHits, 121},
		{"rank_tier", *row.RankTier, 74},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
	if row.MmrDelta != nil {
		t.Errorf("mmr_delta = %d, want nil since no API has it", *row.MmrDelta)
	}
	h.expectEvents("match.enriched")
	want := map[string]any{"id": id, "dotaMatchId": int64(7654321098)}
	if got := h.events.last().payload; !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v, want %#v", got, want)
	}
}

func TestARadiantPlayerLosesWhenDireWins(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(900)
	h.answering(ready(matchWith(ptr(false), ptr(int64(1000)), player(ourAccount, 0))))

	h.enrich(id, 900)

	if got := h.row(id).Result; got != "loss" {
		t.Fatalf("result = %q, want loss", got)
	}
}

func TestADirePlayerWinsWhenDireWins(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(901)
	h.answering(ready(matchWith(ptr(false), ptr(int64(1000)), player(ourAccount, 128))))

	h.enrich(id, 901)

	if got := h.row(id).Result; got != "win" {
		t.Fatalf("result = %q, want win", got)
	}
}

func TestAnUnparsedMatchStaysPendingAndSpendsAnAttempt(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(902)
	h.answering(fetchResult{kind: fetchNotReady})

	h.enrich(id, 902)

	h.expectState(id, "pending")
	h.expectAttempts(id, 1)
	h.expectEvents()
}

func TestAMatchOpenDotaDoesNotHaveYetIsRetriedLater(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(903)
	h.answering(fetchResult{kind: fetchMissing})

	h.enrich(id, 903)

	h.expectState(id, "pending")
	h.expectAttempts(id, 1)
	// The first retry waits backoff(1), two minutes.
	if got := *h.progress(id).NextAfterMs; got != h.now()+2*60_000 {
		t.Fatalf("next_after = %d, want now + 2 minutes", got-h.now())
	}
	h.expectEvents()
}

func TestATransientFailureIsRetriedLater(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(920)
	h.answering(fetchResult{kind: fetchTransient})

	h.enrich(id, 920)

	h.expectState(id, "pending")
	h.expectAttempts(id, 1)
	h.expectEvents()
}

func TestAMatchOlderThanTheSlowLaneWindowFailsWhenItsFastLaneRunsOut(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(904)), CreatedAt: h.now() - SlowLaneWindow.Milliseconds()})
	h.bumpAttempts(id, MaxFastAttempts-1)
	h.answering(fetchResult{kind: fetchMissing})

	h.enrich(id, 904)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
	want := map[string]any{"id": id}
	if got := h.events.last().payload; !reflect.DeepEqual(got, want) {
		t.Fatalf("payload = %#v, want %#v", got, want)
	}
}

func TestAPlayerFoundByNeitherAccountNorHeroFailsForGood(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(905)
	// The only row is a stranger on antimage, and we recorded rubick.
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(stranger, 0))))

	h.enrich(id, 905)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
}

func TestAnEventGameWithoutThePlayerFailsButKeepsItsType(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(906)
	watched := matchWith(ptr(true), ptr(int64(1000)), player(stranger, 0))
	watched.LobbyType, watched.GameMode = ptr(12), ptr(19)
	h.answering(ready(watched))

	h.enrich(id, 906)

	row := h.row(id)
	if row.EnrichmentState != "failed" || row.LobbyType == nil || *row.LobbyType != 12 || row.GameMode == nil || *row.GameMode != 19 {
		t.Fatalf("state %q, lobby %v, mode %v", row.EnrichmentState, row.LobbyType, row.GameMode)
	}
	if row.Result != "" || row.Gpm != nil {
		t.Fatalf("result %q, gpm %v: a stranger's stats were stored", row.Result, row.Gpm)
	}
	h.expectEvents("match.enrichFailed")
}

func TestAPrivateProfileIsAttributedByTheRecordedHero(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(913)
	privateMe := playerOn(nil, ptr(0), rubickID, 300)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), privateMe, player(stranger, 128))))

	h.enrich(id, 913)

	row := h.row(id)
	if row.EnrichmentState != "enriched" || row.Result != "win" || *row.Gpm != 300 {
		t.Fatalf("state %q, result %q, gpm %d", row.EnrichmentState, row.Result, *row.Gpm)
	}
	h.expectEvents("match.enriched")
}

func TestAMirrorHeroMatchIsNotGuessedFromTheHero(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(915)
	anonRadiant := playerOn(nil, ptr(0), rubickID, 300)
	anonDire := playerOn(nil, ptr(128), rubickID, 500)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), anonRadiant, anonDire)))

	h.enrich(id, 915)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
}

func TestTheAccountIDStillWinsInAMirrorHeroMatch(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(916)
	anonRadiant := playerOn(nil, ptr(0), rubickID, 300)
	me := playerOn(ptr(ourAccount), ptr(128), rubickID, 500)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), anonRadiant, me)))

	h.enrich(id, 916)

	row := h.row(id)
	// Slot 128 is Dire and Radiant won.
	if row.EnrichmentState != "enriched" || row.Result != "loss" || *row.Gpm != 500 {
		t.Fatalf("state %q, result %q, gpm %d", row.EnrichmentState, row.Result, *row.Gpm)
	}
	h.expectEvents("match.enriched")
}

func TestARecordedHeroAbsentFromTheScoreboardFailsForGood(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(914)
	anon := playerOn(nil, ptr(0), 1, 300)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), anon, player(stranger, 128))))

	h.enrich(id, 914)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
}

func TestAHeroNewerThanTheBundledTableIsHeldInsteadOfFailed(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(917)), Hero: "npc_dota_hero_brand_new_hero"})
	onNewHero := playerOn(nil, ptr(0), 999, 300)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), onNewHero, player(stranger, 128))))

	h.enrich(id, 917)

	h.expectState(id, "pending")
	h.expectAttempts(id, 0)
	if got := *h.progress(id).NextAfterMs; got != h.now()+30*60_000 {
		t.Fatalf("next_after = now + %d ms, want the 30 minute cap", got-h.now())
	}
	h.expectEvents()
}

func TestAHeroNewerThanTheTableStillEnrichesByAccountID(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(918)), Hero: "npc_dota_hero_brand_new_hero"})
	meOnNewHero := playerOn(ptr(ourAccount), ptr(128), 999, 500)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(stranger, 1), meOnNewHero)))

	h.enrich(id, 918)

	h.expectState(id, "enriched")
	h.expectEvents("match.enriched")
}

func TestAnUnknownHeroOnAnotherRowDoesNotHoldAMappedHero(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(918)
	strangerOnNewHero := playerOn(nil, ptr(0), 999, 300)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), strangerOnNewHero, player(stranger, 128))))

	h.enrich(id, 918)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
}

func TestAnAccountMatchEnrichesDespiteAnUnknownHeroElsewhere(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(919)
	strangerOnNewHero := playerOn(nil, ptr(0), 999, 300)
	me := playerOn(ptr(ourAccount), ptr(128), rubickID, 500)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), strangerOnNewHero, me)))

	h.enrich(id, 919)

	row := h.row(id)
	if row.EnrichmentState != "enriched" || row.Result != "loss" {
		t.Fatalf("state %q, result %q", row.EnrichmentState, row.Result)
	}
	h.expectEvents("match.enriched")
}

func TestEnrichingAnEnrichedRowAgainDoesNothing(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(7654321098)
	source := h.answering(ready(parseFixture(t, "match_response.json")))

	h.enrich(id, 7654321098)
	h.events.clear()
	h.enrich(id, 7654321098)

	h.expectState(id, "enriched")
	h.expectEvents()
	if got := source.fetches.Load(); got != 1 {
		t.Fatalf("fetches = %d, want 1", got)
	}
}

func TestARowWithoutADotaMatchIDIsNeverTouched(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{RecordKind: "manual", EnrichmentState: "gsi_only"})
	source := h.answering(fetchResult{kind: fetchTransient})

	h.enrich(id, 0)

	h.expectState(id, "gsi_only")
	if source.fetches.Load() != 0 {
		t.Fatal("a row without a dota match id was fetched")
	}
	h.expectEvents()
}

func TestWithoutAnAccountIDARowIsHeldRatherThanFailed(t *testing.T) {
	h := newHarness(t)
	if err := h.settings.Update(func(s *settings.Settings) { s.AccountID = nil }); err != nil {
		t.Fatal(err)
	}
	id := h.insertPending(906)
	source := h.answering(ready(parseFixture(t, "match_response.json")))

	h.enrich(id, 906)
	h.enrich(id, 906)

	h.expectState(id, "pending")
	h.expectAttempts(id, 0)
	h.expectEvents()
	if source.fetches.Load() != 0 {
		t.Fatal("OpenDota was asked although nothing can be attributed")
	}
	if got := strings.Count(h.logs.String(), "no account id is set"); got != 1 {
		t.Fatalf("warned %d times, want once", got)
	}
}

func TestWithoutAnAccountIDNoAttemptIsSpentEvenAtTheCap(t *testing.T) {
	h := newHarness(t)
	if err := h.settings.Update(func(s *settings.Settings) { s.AccountID = nil }); err != nil {
		t.Fatal(err)
	}
	id := h.insertPendingWithAttempts(912, MaxFastAttempts-1)
	h.answering(ready(parseFixture(t, "match_response.json")))

	h.enrich(id, 912)

	h.expectState(id, "pending")
	h.expectAttempts(id, MaxFastAttempts-1)
	h.expectEvents()
}

func TestARetryKeepsTheRecordersDurationAndPlayedAt(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(907)), DurationS: ptr(1800), PlayedAt: ptr(int64(1_700_000_000_000))})
	h.answering(fetchResult{kind: fetchNotReady})

	h.enrich(id, 907)

	row := h.row(id)
	if row.EnrichmentState != "pending" || *row.DurationS != 1800 || *row.PlayedAt != 1_700_000_000_000 {
		t.Fatalf("state %q, duration %d, played_at %d", row.EnrichmentState, *row.DurationS, *row.PlayedAt)
	}
	h.expectAttempts(id, 1)
}

func TestFailingKeepsTheRecordersColumns(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{
		DotaMatchID: ptr(int64(908)), DurationS: ptr(2400), PlayedAt: ptr(int64(1_700_000_000_000)),
		CreatedAt: h.now() - SlowLaneWindow.Milliseconds(),
	})
	h.bumpAttempts(id, MaxFastAttempts-1)
	h.answering(fetchResult{kind: fetchMissing})

	h.enrich(id, 908)

	row := h.row(id)
	if row.EnrichmentState != "failed" || *row.DurationS != 2400 || *row.PlayedAt != 1_700_000_000_000 {
		t.Fatalf("state %q, duration %d, played_at %d", row.EnrichmentState, *row.DurationS, *row.PlayedAt)
	}
}

func TestAnUnknownWinnerIsWaitedForNotGuessed(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(909)
	h.answering(ready(matchWith(nil, ptr(int64(1000)), player(ourAccount, 0))))

	h.enrich(id, 909)

	row := h.row(id)
	if row.EnrichmentState != "pending" || row.Result != "" {
		t.Fatalf("state %q, result %q", row.EnrichmentState, row.Result)
	}
	h.expectAttempts(id, 1)
	h.expectEvents()
}

func TestAnUnknownPlayerSlotIsWaitedFor(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(910)
	me := playerOn(ptr(ourAccount), nil, 1, 300)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), me)))

	h.enrich(id, 910)

	row := h.row(id)
	if row.EnrichmentState != "pending" || row.Result != "" {
		t.Fatalf("state %q, result %q", row.EnrichmentState, row.Result)
	}
	h.expectEvents()
}

func TestAMissingStartTimeKeepsTheRecordersPlayedAt(t *testing.T) {
	h := newHarness(t)
	id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(911)), DurationS: ptr(1800), PlayedAt: ptr(int64(1_700_000_000_000))})
	m := matchWith(ptr(true), nil, player(ourAccount, 0))
	m.Duration = ptr(2400)
	h.answering(ready(m))

	h.enrich(id, 911)

	row := h.row(id)
	if row.EnrichmentState != "enriched" || row.Result != "win" {
		t.Fatalf("state %q, result %q", row.EnrichmentState, row.Result)
	}
	// OpenDota's duration wins when present; its missing start time keeps the recorder's.
	if *row.DurationS != 2400 || *row.PlayedAt != 1_700_000_000_000 {
		t.Fatalf("duration %d, played_at %d", *row.DurationS, *row.PlayedAt)
	}
}

func TestTheFastLaneBacksOffFromAMinuteToThirtyMinutes(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30, 30, 30, 30}
	for attempts, minutes := range want {
		if got := backoff(attempts); got != minutes*time.Minute {
			t.Errorf("backoff(%d) = %v, want %v", attempts, got, minutes*time.Minute)
		}
	}
}

func TestAMatchThatRunsOutOfFastAttemptsMovesToTheSlowLane(t *testing.T) {
	h := newHarness(t)
	id := h.insertPendingWithAttempts(930, MaxFastAttempts-1)
	h.answering(fetchResult{kind: fetchMissing})

	h.enrich(id, 930)

	h.expectState(id, "pending")
	h.expectAttempts(id, MaxFastAttempts)
	if got := *h.progress(id).NextAfterMs; got != h.now()+SlowLaneInterval.Milliseconds() {
		t.Fatalf("next_after = now + %v, want %v", time.Duration(got-h.now())*time.Millisecond, SlowLaneInterval)
	}
	h.expectEvents()
	if !strings.Contains(h.logs.String(), "retrying every few hours") {
		t.Fatal("entering the slow lane was not logged")
	}
}

func TestTheSlowLaneKeepsTryingUntilAWeekAfterTheMatchThenFails(t *testing.T) {
	h := newHarness(t)
	created := h.now()
	id := h.insertPendingWithAttempts(931, MaxFastAttempts-1)
	h.answering(fetchResult{kind: fetchMissing})
	deadline := created + SlowLaneWindow.Milliseconds()

	tries := 0
	for h.row(id).EnrichmentState == "pending" {
		h.enrich(id, 931)
		tries++
		if next := h.progress(id).NextAfterMs; next != nil {
			if *next > deadline {
				t.Fatalf("a retry was scheduled %d ms past the window", *next-deadline)
			}
			h.wall.Store(*next)
		}
		if tries > 100 {
			t.Fatal("the slow lane never ended")
		}
	}

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
	if h.now() != deadline {
		t.Fatalf("failed at %d, want the end of the window %d", h.now(), deadline)
	}
	// Seven days at six hours apart, plus the one that lands on the window's end.
	if want := int(SlowLaneWindow/SlowLaneInterval) + 1; tries != want {
		t.Fatalf("slow lane tries = %d, want %d", tries, want)
	}
}

func TestASlowLaneMatchIsEnrichedWhenOpenDotaComesBack(t *testing.T) {
	h := newHarness(t)
	id := h.insertPendingWithAttempts(932, MaxFastAttempts+3)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(ourAccount, 0))))

	h.enrich(id, 932)

	h.expectState(id, "enriched")
	h.expectEvents("match.enriched")
}

func TestAnAttributionFailureInTheSlowLaneIsStillFinal(t *testing.T) {
	h := newHarness(t)
	id := h.insertPendingWithAttempts(933, MaxFastAttempts+3)
	h.answering(ready(matchWith(ptr(true), ptr(int64(1000)), player(stranger, 0))))

	h.enrich(id, 933)

	h.expectState(id, "failed")
	h.expectEvents("match.enrichFailed")
}

func TestAnUnknownWinnerInTheSlowLaneWaitsSixHours(t *testing.T) {
	h := newHarness(t)
	id := h.insertPendingWithAttempts(934, MaxFastAttempts)
	h.answering(ready(matchWith(nil, ptr(int64(1000)), player(ourAccount, 0))))

	h.enrich(id, 934)

	h.expectState(id, "pending")
	if got := *h.progress(id).NextAfterMs; got != h.now()+SlowLaneInterval.Milliseconds() {
		t.Fatalf("next_after = now + %d ms", got-h.now())
	}
}

func TestACancelledFetchSpendsNoAttempt(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(935)
	cancelled, cancel := contextWithCancel()
	h.enricher.source = cancellingSource{cancel: cancel}

	h.enricher.enrich(cancelled, id, 935)

	h.expectState(id, "pending")
	h.expectAttempts(id, 0)
	h.expectEvents()
}

func TestADeletedRowIsSkipped(t *testing.T) {
	h := newHarness(t)
	id := h.insertPending(936)
	source := h.answering(fetchResult{kind: fetchMissing})
	if _, err := h.store.DeleteMatch(ctx, id); err != nil {
		t.Fatal(err)
	}

	h.enrich(id, 936)

	if source.fetches.Load() != 0 {
		t.Fatal("a deleted row was fetched")
	}
	h.expectEvents()
}

func TestSortFailedRecordsTheTypeOfOldFailedEventGames(t *testing.T) {
	h := newHarness(t)
	h.enricher.sortPause = 0
	failed := func(dotaMatchID, createdAt int64) int64 {
		return h.insert(store.NewMatch{DotaMatchID: ptr(dotaMatchID), EnrichmentState: "failed", CreatedAt: createdAt})
	}
	first, second := failed(1, h.now()), failed(2, h.now())
	tooOld := failed(3, h.now()-sortWindow.Milliseconds()-1)
	pending := h.insertPending(4)
	noID := h.insert(store.NewMatch{EnrichmentState: "failed"})
	watched := matchWith(ptr(true), ptr(int64(1000)), player(stranger, 0))
	watched.LobbyType, watched.GameMode = ptr(12), ptr(19)
	source := h.answering(ready(watched))

	h.enricher.SortFailed(ctx)

	for _, id := range []int64{first, second} {
		row := h.row(id)
		if row.EnrichmentState != "failed" || row.GameMode == nil || *row.GameMode != 19 {
			t.Errorf("row %d: state %q, mode %v", id, row.EnrichmentState, row.GameMode)
		}
	}
	for _, id := range []int64{tooOld, pending, noID} {
		if h.row(id).GameMode != nil {
			t.Errorf("row %d was given a type", id)
		}
	}
	h.expectEvents("match.enrichFailed", "match.enrichFailed")

	h.enricher.SortFailed(ctx)
	if got := source.fetches.Load(); got != 2 {
		t.Errorf("fetches = %d, want 2: a sorted match is not asked for again", got)
	}
}

func TestSortFailedLeavesOtherMatchesUnsorted(t *testing.T) {
	for name, result := range map[string]fetchResult{
		"ranked":  ready(matchWith(ptr(true), ptr(int64(1000)), player(stranger, 0))),
		"missing": {kind: fetchMissing},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			id := h.insert(store.NewMatch{DotaMatchID: ptr(int64(5)), EnrichmentState: "failed"})
			h.answering(result)

			h.enricher.SortFailed(ctx)

			if row := h.row(id); row.LobbyType != nil || row.GameMode != nil {
				t.Errorf("lobby %v, mode %v, want neither", row.LobbyType, row.GameMode)
			}
			h.expectEvents()
		})
	}
}
