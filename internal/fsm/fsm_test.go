package fsm

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

func wallNow() int64 { return time.Now().UnixMilli() }

func TestGameInProgressIsAValidEntryState(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(playingFrame())

	f.wantState(StateRecording)
	f.wantStarts(1)
}

// Idle OBS holds no audio captures, so the start has to add them before the readiness gate looks.
func TestStartAttachesTheAudioCapturesBeforeTheReadinessGate(t *testing.T) {
	f := newFixture(t)
	f.obs.readyNeedsAudio = true

	f.machine.OnFrame(playingFrame())

	if !f.obs.audioAttached {
		t.Error("audio was not attached")
	}
	f.wantState(StateRecording)
}

func TestReleaseIdleAudioOnlyWhileNothingRecords(t *testing.T) {
	f := newFixture(t)

	f.machine.ReleaseIdleAudio()
	if f.obs.detachCalls != 1 {
		t.Fatalf("idle: detach calls = %d, want 1", f.obs.detachCalls)
	}

	f.machine.OnFrame(playingFrame())
	f.machine.ReleaseIdleAudio()
	if f.obs.detachCalls != 1 {
		t.Fatalf("recording: detach calls = %d, want the captures kept", f.obs.detachCalls)
	}

	f.machine.OnFrame(postGameFrame())
	f.obs.recording = true // an output the machine no longer tracks, e.g. started by hand in OBS
	f.machine.ReleaseIdleAudio()
	if f.obs.detachCalls != 1 {
		t.Fatalf("OBS still recording: detach calls = %d, want the captures kept", f.obs.detachCalls)
	}
}

// During the blocking start OBS isn't recording yet, so a non-idle state is what keeps the updater
// from tearing OBS down mid-arm.
func TestArmingReportsArmedDuringTheBlockingStart(t *testing.T) {
	f := newFixture(t)
	var during State
	f.obs.duringStart = func() { during = f.machine.State() }

	f.machine.OnFrame(playingFrame())

	if during != StateArmed {
		t.Fatalf("state during start = %v, want armed", during)
	}
	f.wantState(StateRecording)
}

func TestFailedStartResetsToIdleSoTheNextFrameRetries(t *testing.T) {
	f := newFixture(t)
	f.obs.startFails = true

	f.machine.OnFrame(playingFrame())

	f.wantState(StateIdle)
	f.wantStarts(1)
}

// OnFrame no-ops on armed, so anything escaping the start must still un-arm, or recording silently
// dies for the session and the updater reads busy forever.
func TestFailedStartWithAnUnexpectedErrorAlsoResetsToIdle(t *testing.T) {
	f := newFixture(t)
	f.obs.startFailsRaw = true

	f.machine.OnFrame(playingFrame())

	f.wantState(StateIdle)
	f.wantStarts(1)
}

func TestPanicDuringTheStartAlsoResetsToIdle(t *testing.T) {
	f := newFixture(t)
	f.obs.startPanics = true

	f.machine.OnFrame(playingFrame())

	f.wantState(StateIdle)
	f.wantStarts(1)
}

// A finalize that gave up leaves OBS writing with the machine idle, and ForceFinalize is a no-op
// there. Without this the stop button the user sees couldn't actually stop OBS.
func TestStopOrphanedRecordingWhileIdleWithOBSStillRecordingStopsIt(t *testing.T) {
	f := newFixture(t)
	f.obs.recording = true

	if !f.machine.StopOrphanedRecording() {
		t.Fatal("expected the output to be stopped")
	}

	f.wantStops(1)
	if f.obs.recording {
		t.Error("OBS is still recording")
	}
}

func TestStopOrphanedRecordingIsANoOpWhileRecordingNormally(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(playingFrame())

	if f.machine.StopOrphanedRecording() {
		t.Fatal("a tracked recording is the machine's to finalize")
	}

	f.wantStops(0)
	f.wantState(StateRecording)
}

func TestStopOrphanedRecordingIsANoOpWhenOBSIsNotRecording(t *testing.T) {
	f := newFixture(t)

	if f.machine.StopOrphanedRecording() {
		t.Fatal("nothing to stop")
	}
	f.wantStops(0)
}

func TestStopOrphanedRecordingReportsFalseWhenTheStopFails(t *testing.T) {
	f := newFixture(t)
	f.obs.recording = true
	f.obs.stopFailsHard = true

	if f.machine.StopOrphanedRecording() {
		t.Fatal("the failed stop must be reported as not stopped")
	}
	if !f.obs.recording {
		t.Error("OBS should still be recording")
	}
}

func TestHeroSelectionArmsEarlyEvenWithoutAPlayerBlock(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(frame().state(heroSelection).noHero().activity("").build())

	f.wantState(StateRecording)
	f.wantStarts(1)
}

func TestDuplicateFramesStartExactlyOnce(t *testing.T) {
	f := newFixture(t)

	for range 3 {
		f.machine.OnFrame(playingFrame())
	}

	f.wantStarts(1)
	f.wantState(StateRecording)
}

// Dota streams arm-state frames at 10 Hz before the horn. They're all the same match, or one draft
// would be shredded into dozens of tiny recordings.
func TestRepeatedArmStateFramesOfTheSameDraftDoNotRoll(t *testing.T) {
	f := newFixture(t)
	draft := frame().state(heroSelection).noHero().activity("").build()

	f.machine.OnFrame(draft)
	for range 10 {
		f.machine.OnFrame(draft)
	}
	for range 6 {
		f.machine.OnFrame(frame().state(preGameState).noHero().activity("").build())
	}

	f.wantStarts(1)
	f.wantStops(0)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d, want none", len(rows))
	}
	f.wantState(StateRecording)
}

func TestArmStateWhileRecordingFinalizesTheOldRecordingAndStartsANewOne(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").hero("npc_dota_hero_lina").build())

	f.machine.OnFrame(frame().state(heroSelection).noHero().activity("").build())

	f.wantState(StateRecording)
	f.wantStops(1)
	f.wantStarts(2)
	rows := f.matches()
	if len(rows) != 1 || *rows[0].DotaMatchID != 111 || rows[0].Hero != "npc_dota_hero_lina" {
		t.Fatalf("rows = %+v", rows)
	}
	if f.machine.session == nil || f.machine.session.matchID != 0 {
		t.Fatalf("session = %+v, want a fresh one", f.machine.session)
	}
}

func TestADifferentMatchIDWhileRecordingFinalizesAndRedispatches(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").hero("npc_dota_hero_lina").build())

	f.machine.OnFrame(frame().matchID(222).state(inProgress).activity("playing").hero("npc_dota_hero_rubick").build())

	f.wantState(StateRecording)
	f.wantStops(1)
	f.wantStarts(2)
	rows := f.matches()
	if len(rows) != 1 || *rows[0].DotaMatchID != 111 || rows[0].Hero != "npc_dota_hero_lina" {
		t.Fatalf("rows = %+v", rows)
	}
	if f.machine.session.matchID != 222 || f.machine.session.hero != "npc_dota_hero_rubick" {
		t.Fatalf("session = %+v", f.machine.session)
	}
}

func TestHeroDemoWithDemoRecordingOffNeverStarts(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(frame().heroDemo().state(heroSelection).noHero().activity("").build())
	for range 5 {
		f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())
	}

	f.wantState(StateIdle)
	f.wantStarts(0)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestHeroDemoWithDemoRecordingOnRecordsLikeARealMatch(t *testing.T) {
	f := newFixture(t)
	f.enableDemoRecording()

	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())

	f.wantState(StateRecording)
	f.wantStarts(1)
}

func TestDemoArmFrameWhileRecordingARealMatchFinalizesButDoesNotStartTheDemo(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").hero("npc_dota_hero_lina").build())

	f.machine.OnFrame(frame().heroDemo().state(heroSelection).noHero().activity("").build())

	f.wantState(StateIdle)
	f.wantStops(1)
	f.wantStarts(1)
	if rows := f.matches(); len(rows) != 1 || *rows[0].DotaMatchID != 111 {
		t.Fatalf("rows = %+v", rows)
	}
}

// The demo enters straight at GAME_IN_PROGRESS, so neither the match-id guard (a demo's id is 0) nor
// the arm-state guard can see the transition. Only the demo flag flip can.
func TestDemoInProgressFrameWhileRecordingARealMatchRollsAndTheDemoStaysBlocked(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").hero("npc_dota_hero_lina").build())

	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())

	f.wantState(StateIdle)
	f.wantStops(1)
	f.wantStarts(1)
	if rows := f.matches(); len(rows) != 1 || *rows[0].DotaMatchID != 111 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestRealMatchFrameWhileRecordingADemoRollsAndRecordsTheMatch(t *testing.T) {
	f := newFixture(t)
	f.enableDemoRecording()
	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())

	f.machine.OnFrame(frame().matchID(222).state(inProgress).activity("playing").hero("npc_dota_hero_rubick").build())

	f.wantState(StateRecording)
	f.wantStops(1)
	f.wantStarts(2)
	rows := f.matches()
	if len(rows) != 1 || rows[0].DotaMatchID != nil {
		t.Fatalf("rows = %+v, want the demo finalized with no match id", rows)
	}
	if f.machine.session.matchID != 222 {
		t.Fatalf("match id = %d", f.machine.session.matchID)
	}
}

// The demo addon ships a map per season. A gate that knew hero_demo_main alone recorded a demo on
// hero_demo_frostivus with the setting off.
func TestHeroDemoOnASeasonalMapWithDemoRecordingOffNeverStarts(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(frame().heroDemoOn("hero_demo_frostivus").state(heroSelection).noHero().activity("").build())
	for range 5 {
		f.machine.OnFrame(frame().heroDemoOn("hero_demo_frostivus").state(inProgress).activity("playing").build())
	}

	f.wantState(StateIdle)
	f.wantStarts(0)
	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d", len(rows))
	}
}

// A match is found while the demo runs. Its loading frames come before its HERO_SELECTION, carry its
// id already and a player block back at 0/0/0.
func TestNextMatchLoadingWhileRecordingASeasonalDemoEndsTheDemoWithoutThatMatchsID(t *testing.T) {
	f := newFixture(t)
	f.enableDemoRecording()
	f.machine.OnFrame(frame().heroDemoOn("hero_demo_frostivus").state(inProgress).activity("playing").
		hero("npc_dota_hero_abaddon").kills(53).deaths(1).build())
	f.wantState(StateRecording)

	f.machine.OnFrame(frame().matchID(222).state(loadingState).noHero().activity("").build())

	f.wantStops(1)
	f.wantState(StateIdle) // a loading frame arms nothing
	rows := f.matches()
	if len(rows) != 1 || rows[0].DotaMatchID != nil {
		t.Fatalf("rows = %+v, want the demo finalized with no match id", rows)
	}
	if rows[0].Hero != "npc_dota_hero_abaddon" || *rows[0].Kills != 53 || *rows[0].Deaths != 1 {
		t.Fatalf("row = %+v, want the demo's own score, not the next match's zeros", rows[0])
	}

	f.machine.OnFrame(frame().matchID(222).state(heroSelection).noHero().activity("").build())

	f.wantState(StateRecording)
	f.wantStarts(2)
	if f.machine.session.matchID != 222 {
		t.Fatalf("match id = %d", f.machine.session.matchID)
	}
}

// A match is accepted while the demo runs, and the demo closes to the menu before the match loads. A
// menu frame has no map block, and its player block has no score in it, which reads as 0/0/0.
func TestMenuFramesBetweenADemoAndTheNextMatchLeaveTheDemosScoreAlone(t *testing.T) {
	f := newFixture(t)
	f.enableDemoRecording()
	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").
		hero("npc_dota_hero_life_stealer").build())
	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").
		hero("npc_dota_hero_life_stealer").kills(1).build())

	for range 3 {
		f.machine.OnFrame(frame().mapName("").state(gsi.UnknownState).noHero().activity("menu").build())
	}
	f.wantState(StateRecording)
	f.machine.OnFrame(frame().matchID(222).state(loadingState).noHero().activity("").build())

	f.wantStops(1)
	rows := f.matches()
	if len(rows) != 1 || rows[0].DotaMatchID != nil {
		t.Fatalf("rows = %+v, want the demo finalized with no match id", rows)
	}
	if rows[0].Hero != "npc_dota_hero_life_stealer" || *rows[0].Kills != 1 {
		t.Fatalf("row = %+v, want the demo's own score, not the menu's zeros", rows[0])
	}
	if markers := f.markers(rows[0].ID); len(markers) != 1 || markers[0].Type != "kill" {
		t.Fatalf("markers = %+v, want the demo's one kill", markers)
	}
}

// The same menu frames after a real match is left without a POST_GAME: the row is enriched later,
// but until then it shows what was recorded.
func TestMenuFramesAfterLeavingAMatchLeaveItsScoreAlone(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").
		kills(4).deaths(2).assists(9).build())

	f.machine.OnFrame(frame().mapName("").state(gsi.UnknownState).noHero().activity("menu").build())
	f.machine.ForceFinalize()

	rows := f.matches()
	if len(rows) != 1 || *rows[0].Kills != 4 || *rows[0].Deaths != 2 || *rows[0].Assists != 9 {
		t.Fatalf("rows = %+v, want 4/2/9", rows)
	}
}

// A local lobby: not a demo map, match id 0 throughout. It is left without a POST_GAME, then a real
// match loads. Nothing but the id tells the two apart before HERO_SELECTION.
func TestMatchIDAppearingAfterAnIDlessGameWasInProgressRollsInsteadOfBeingAdopted(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).activity("playing").hero("npc_dota_hero_lina").kills(7).build())
	f.wantState(StateRecording)

	f.machine.OnFrame(frame().matchID(222).state(loadingState).noHero().activity("").build())

	f.wantStops(1)
	f.wantState(StateIdle)
	rows := f.matches()
	if len(rows) != 1 || rows[0].DotaMatchID != nil || *rows[0].Kills != 7 {
		t.Fatalf("rows = %+v", rows)
	}
}

// The first frames of a draft may not carry the id yet. Until the game is in progress a late id is
// this match's own and must not split it.
func TestMatchIDArrivingBeforeGameInProgressIsAdoptedByTheSameRecording(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(heroSelection).noHero().activity("").build())
	f.wantState(StateRecording)

	f.machine.OnFrame(frame().matchID(111).state(strategyState).noHero().activity("").build())
	f.machine.OnFrame(frame().matchID(111).state(inProgress).activity("playing").build())

	f.wantStops(0)
	f.wantStarts(1)
	if f.machine.session.matchID != 111 {
		t.Fatalf("match id = %d", f.machine.session.matchID)
	}
}

// A heartbeat frame has no map block, which carries no identity, so it can't flip the demo guard.
func TestMapNamelessHeartbeatWhileRecordingADemoDoesNotRoll(t *testing.T) {
	f := newFixture(t)
	f.enableDemoRecording()
	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())

	for range 3 {
		f.machine.OnFrame(frame().mapName("").state(gsi.UnknownState).noHero().noPlayer().build())
	}
	f.machine.OnFrame(frame().heroDemo().state(inProgress).activity("playing").build())

	f.wantState(StateRecording)
	f.wantStops(0)
	f.wantStarts(1)
}

func TestUnknownStateIsANoOp(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(frame().state(gsi.UnknownState).build())
	f.machine.OnFrame(frame().state("DOTA_GAMERULES_STATE_SOME_FUTURE_STATE").build())

	f.wantState(StateIdle)
	f.wantStarts(0)
}

func TestGameInProgressWithMenuActivityDoesNotStart(t *testing.T) {
	f := newFixture(t)

	f.machine.OnFrame(frame().state(inProgress).activity("menu").build())

	f.wantState(StateIdle)
	f.wantStarts(0)
}

func TestOBSDownStaysIdleAndRetriesOnTheNextFrame(t *testing.T) {
	f := newFixture(t)
	f.obs.connected = false

	f.machine.OnFrame(playingFrame())
	f.wantState(StateIdle)
	f.wantStarts(0)

	f.obs.connected = true
	f.machine.OnFrame(playingFrame())
	f.wantState(StateRecording)
	f.wantStarts(1)
}

func TestOBSConnectedButNotReadyStaysIdleAndRetriesWhenReady(t *testing.T) {
	f := newFixture(t)
	f.obs.ready = false

	f.machine.OnFrame(playingFrame())
	f.wantState(StateIdle)
	f.wantStarts(0)

	f.obs.ready = true
	f.machine.OnFrame(playingFrame())
	f.wantState(StateRecording)
	f.wantStarts(1)
}

func TestPostGameStopsAndPersistsOneMatchRowWithItsMarkers(t *testing.T) {
	f := newFixture(t)
	hero := "npc_dota_hero_drow_ranger"
	f.machine.OnFrame(frame().state(inProgress).hero(hero).kills(0).deaths(0).assists(0).build())
	f.wantState(StateRecording)

	f.machine.OnFrame(frame().state(inProgress).hero(hero).kills(1).deaths(0).assists(0).alive(true).build())
	f.machine.OnFrame(frame().state(inProgress).hero(hero).kills(2).deaths(1).assists(0).alive(false).build())
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(1)

	rows := f.matches()
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.Hero != hero || *row.Kills != 2 || *row.Deaths != 1 || row.VideoPath != `C:\videos\match.mkv` || row.EnrichmentState != "pending" {
		t.Fatalf("row = %+v", row)
	}

	var types []string
	for _, marker := range f.markers(row.ID) {
		types = append(types, marker.Type)
	}
	sort.Strings(types)
	if fmt.Sprint(types) != "[death kill kill]" {
		t.Fatalf("markers = %v", types)
	}

	// A screenshot after the scene goes idle is black, so the thumbnail must come first.
	if f.thumbs.calls.Load() != 1 {
		t.Fatalf("thumbnail calls = %d", f.thumbs.calls.Load())
	}
	if f.thumbs.atSeq.Load() >= f.obs.stoppedAtSeq {
		t.Error("the thumbnail must be captured before the stop")
	}
	if f.events.count("match.recorded") != 1 {
		t.Errorf("match.recorded events = %d", f.events.count("match.recorded"))
	}
}

// dota_match_id isn't unique since V7, so a split match keeps its link on every part and each is
// enriched.
func TestPostGameWhenTheMatchIDIsAlreadyRecordedKeepsTheLinkOnBoth(t *testing.T) {
	f := newFixture(t)
	const matchID = int64(8873844218)
	existing, err := f.store.InsertMatch(ctx, store.NewMatch{
		DotaMatchID:         int64Ptr(matchID),
		EnrichmentState:     "enriched",
		Hero:                "npc_dota_hero_spectre",
		Result:              "loss",
		DurationS:           intPtr(600),
		PlayedAt:            int64Ptr(1_000),
		VideoPath:           `C:\videos\first.mkv`,
		CreatedAt:           1_000,
		RecordStartedWallMs: int64Ptr(1_000),
	})
	if err != nil {
		t.Fatal(err)
	}

	f.machine.OnFrame(frame().matchID(matchID).state(inProgress).hero("npc_dota_hero_spectre").build())
	f.wantState(StateRecording)
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	rows := f.matches()
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	var fresh store.Match
	for _, row := range rows {
		if *row.DotaMatchID != matchID {
			t.Fatalf("row lost its match link: %+v", row)
		}
		if row.ID != existing {
			fresh = row
		}
	}
	if fresh.EnrichmentState != "pending" || fresh.VideoPath != `C:\videos\match.mkv` || fresh.Hero != "npc_dota_hero_spectre" {
		t.Fatalf("fresh = %+v", fresh)
	}
	if f.events.count("match.recorded") != 1 {
		t.Errorf("match.recorded events = %d", f.events.count("match.recorded"))
	}
}

func TestJournalTracksTheSessionAndIsDeletedOnASuccessfulFinalize(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().wall(1_000).state(inProgress).hero("npc_dota_hero_rubick").kills(0).deaths(0).assists(0).build())

	sessionID := f.machine.session.surrogateID
	sessions := f.unfinished()
	if len(sessions) != 1 || sessions[0].SessionID != sessionID || sessions[0].State != "recording" ||
		sessions[0].Hero != "npc_dota_hero_rubick" || *sessions[0].LastFrameWallMs != 1_000 {
		t.Fatalf("sessions = %+v", sessions)
	}

	f.machine.OnFrame(frame().wall(2_000).state(inProgress).hero("npc_dota_hero_rubick").kills(1).deaths(0).assists(0).paused(true).build())
	f.machine.OnFrame(frame().wall(3_000).state(inProgress).hero("npc_dota_hero_rubick").kills(1).deaths(0).assists(0).paused(false).build())

	events := f.events_(sessionID)
	if len(events) != 3 || events[0].Type != "marker" || events[1].Type != "pause_open" || events[2].Type != "pause_close" {
		t.Fatalf("events = %+v", events)
	}

	f.machine.OnFrame(frame().wall(4_000).state(postGameState).noHero().build())

	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v", sessions)
	}
	if events := f.events_(sessionID); len(events) != 0 {
		t.Fatalf("events = %+v", events)
	}
}

func steppingClock(nanos func(read int) int64, wall func() int64) clock.Source {
	var reads atomic.Int64
	return clock.New(func() int64 { return nanos(int(reads.Add(1) - 1)) }, wall)
}

func TestPersistedAnchorAndMarkerOffsetsUseTheOBSConfirmedStart(t *testing.T) {
	f := newFixture(t)
	confirmedMs := wallNow() - 10_000
	f.obs.nextConfirmedAt = confirmedMs
	machine := f.newMachine(steppingClock(func(read int) int64 {
		if read == 0 {
			return anchorNanos
		}
		return anchorNanos + 8_000_000_000
	}, wallNow))

	machine.OnFrame(frame().wall(confirmedMs - 20_000).mono(anchorNanos).state(inProgress).hero("npc_dota_hero_rubick").kills(0).deaths(0).assists(0).build())
	// If the offset regressed to the wall clock this would read 13.5, not 3.5.
	machine.OnFrame(frame().wall(confirmedMs + 10_000).mono(anchorNanos + 3_500_000_000).state(inProgress).hero("npc_dota_hero_rubick").kills(1).deaths(0).assists(0).build())
	machine.OnFrame(frame().wall(confirmedMs + 8_000).mono(anchorNanos + 8_000_000_000).state(postGameState).noHero().build())

	row := f.matches()[0]
	if *row.RecordStartedWallMs != confirmedMs {
		t.Errorf("record started = %d, want %d", *row.RecordStartedWallMs, confirmedMs)
	}
	markers := f.markers(row.ID)
	if len(markers) != 1 || markers[0].Type != "kill" || math.Abs(markers[0].VideoOffsetS-3.5) > 0.001 {
		t.Fatalf("markers = %+v", markers)
	}
}

// A backward NTP step mustn't shrink the stored duration or drag late markers to zero.
func TestFinalizeDurationAndMarkerClampFollowTheMonotonicClock(t *testing.T) {
	f := newFixture(t)
	const anchor = int64(2_000_000_000_000)
	finalize := anchor + 300*1_000_000_000
	backwardWall := wallNow() - 3_600_000
	machine := f.newMachine(steppingClock(func(read int) int64 {
		if read == 0 {
			return anchor
		}
		return finalize
	}, func() int64 { return backwardWall }))

	machine.OnFrame(frame().mono(anchor).state(inProgress).hero("npc_dota_hero_lina").kills(0).deaths(0).assists(0).build())
	machine.OnFrame(frame().mono(anchor + 250*1_000_000_000).state(inProgress).hero("npc_dota_hero_lina").kills(1).deaths(0).assists(0).build())
	machine.OnFrame(postGameFrame())

	row := f.matches()[0]
	if *row.DurationS != 300 {
		t.Errorf("duration = %d, want 300", *row.DurationS)
	}
	markers := f.markers(row.ID)
	if len(markers) != 1 || markers[0].Type != "kill" || math.Abs(markers[0].VideoOffsetS-250) > 0.001 {
		t.Fatalf("markers = %+v", markers)
	}
}

// duration_s is floored for storage, but flooring the clamp would seek up to a second early.
func TestAMarkerInTheFinalPartialSecondIsNotFlooredByTheDurationClamp(t *testing.T) {
	f := newFixture(t)
	const anchor = int64(2_000_000_000_000)
	finalize := anchor + 300_750_000_000
	machine := f.newMachine(steppingClock(func(read int) int64 {
		if read == 0 {
			return anchor
		}
		return finalize
	}, wallNow))

	machine.OnFrame(frame().mono(anchor).state(inProgress).hero("npc_dota_hero_lina").kills(0).deaths(0).assists(0).build())
	machine.OnFrame(frame().mono(anchor + 300_500_000_000).state(inProgress).hero("npc_dota_hero_lina").kills(1).deaths(0).assists(0).build())
	machine.OnFrame(postGameFrame())

	row := f.matches()[0]
	if *row.DurationS != 300 {
		t.Errorf("duration = %d, want the floored 300", *row.DurationS)
	}
	markers := f.markers(row.ID)
	if len(markers) != 1 || math.Abs(markers[0].VideoOffsetS-300.5) > 0.001 {
		t.Fatalf("markers = %+v", markers)
	}
}

func TestFinalizePersistsTheRealVideoFileSizeForRetention(t *testing.T) {
	f := newFixture(t)
	video := filepath.Join(f.dir, "sized-video.mkv")
	if err := os.WriteFile(video, []byte("pretend obs wrote these bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.obs.savedPath = video

	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())

	row := f.matches()[0]
	info, _ := os.Stat(video)
	if row.VideoPath != video || *row.FileSizeBytes != info.Size() {
		t.Fatalf("row = %+v", row)
	}
}

// OBS answers the stop and then writes on for a moment, so the size finalize read is short.
func TestTheFileOBSClosesAfterFinalizeCorrectsTheStoredSize(t *testing.T) {
	f := newFixture(t)
	video := filepath.Join(f.dir, "still-closing.mp4")
	if err := os.WriteFile(video, []byte("what obs had written when it answered the stop"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.obs.savedPath = video
	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())
	early := *f.matches()[0].FileSizeBytes

	file, err := os.OpenFile(video, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(", then the rest of its buffer and the index"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	f.machine.RecordingFileClosed(video)

	info, _ := os.Stat(video)
	if got := *f.matches()[0].FileSizeBytes; got != info.Size() || got <= early {
		t.Fatalf("size = %d, want the closed file's %d, more than the early %d", got, info.Size(), early)
	}
}

func TestAClosedFileThatIsNoRowsVideoChangesNothing(t *testing.T) {
	f := newFixture(t)
	video := filepath.Join(f.dir, "sized-video.mp4")
	if err := os.WriteFile(video, []byte("a recording"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.obs.savedPath = video
	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())
	before := f.matches()

	stray := filepath.Join(f.dir, "obs-stopped-this-one-itself.mp4")
	if err := os.WriteFile(stray, []byte("an output no row points at yet"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.machine.RecordingFileClosed(stray)
	f.machine.RecordingFileClosed(filepath.Join(f.dir, "gone-before-it-was-read.mp4"))

	if after := f.matches(); !reflect.DeepEqual(after, before) {
		t.Fatalf("rows = %+v, want %+v", after, before)
	}
	f.wantState(StateIdle)
}

func TestThumbnailFailureDoesNotLoseTheRecording(t *testing.T) {
	f := newFixture(t)
	f.thumbs.err = errors.New("no scene")

	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())

	rows := f.matches()
	if len(rows) != 1 || rows[0].ThumbPath != "" {
		t.Fatalf("rows = %+v", rows)
	}
	f.wantState(StateIdle)
	if f.events.count("match.recorded") != 1 {
		t.Errorf("match.recorded events = %d", f.events.count("match.recorded"))
	}
}

func TestThumbnailPanicDoesNotLoseTheRecording(t *testing.T) {
	f := newFixture(t)
	f.thumbs.panics = true
	f.thumbs.panicMsg = "boom"

	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())

	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d, want the row persisted anyway", len(rows))
	}
	f.wantState(StateIdle)
}

func TestForceFinalizeStopsAnInFlightRecording(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(playingFrame())
	f.wantState(StateRecording)

	f.machine.ForceFinalize()

	f.wantState(StateIdle)
	f.wantStops(1)
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d", len(rows))
	}

	f.machine.ForceFinalize()
	if rows := f.matches(); len(rows) != 1 {
		t.Fatalf("rows = %d, want the idle call to be a no-op", len(rows))
	}
}

func TestAPlayerBlockDropoutThenForceFinalizeKeepsTheLastGoodScore(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_juggernaut").kills(2).deaths(1).assists(3).build())
	f.wantState(StateRecording)

	f.machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_juggernaut").noPlayer().build())
	f.machine.ForceFinalize()

	row := f.matches()[0]
	if *row.Kills != 2 || *row.Deaths != 1 || *row.Assists != 3 {
		t.Fatalf("row = %+v", row)
	}
}

// A stuck STOPPING would silently kill recording for the rest of the session.
func TestPersistFailureDuringFinalizeDoesNotStrandStoppingAndCanRecordAgain(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(playingFrame())
	f.wantState(StateRecording)
	f.failWrites("matches")

	f.machine.OnFrame(postGameFrame())
	f.wantState(StateIdle)
	f.wantStops(1)

	f.machine.OnFrame(playingFrame())
	f.wantState(StateRecording)
	f.wantStarts(2)
}

func TestPersistFailureDuringFinalizeKeepsTheJournalForRecovery(t *testing.T) {
	f := newFixture(t)
	f.machine.OnFrame(playingFrame())
	sessionID := f.machine.session.surrogateID
	f.failWrites("matches")

	f.machine.OnFrame(postGameFrame())

	if rows := f.matches(); len(rows) != 0 {
		t.Fatalf("rows = %d", len(rows))
	}
	sessions := f.unfinished()
	if len(sessions) != 1 || sessions[0].SessionID != sessionID || sessions[0].State != "stopping" {
		t.Fatalf("sessions = %+v", sessions)
	}
}

// Must not abort finalize and strand OBS recording with no row written.
func TestAnUnexpectedStopFailureStillPersistsTheRowAndResetsToIdle(t *testing.T) {
	f := newFixture(t)
	f.obs.stopFailsHard = true

	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(2)
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestATransientStopFailureRetriesOnceAndPersistsTheVideoPath(t *testing.T) {
	f := newFixture(t)
	f.obs.stopFailures = 1

	f.machine.OnFrame(playingFrame())
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(2)
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\match.mkv` {
		t.Fatalf("rows = %+v", rows)
	}
	if f.obs.recording {
		t.Error("OBS is still recording")
	}
}

func TestAStopFailureWithoutAnActiveRecordingDoesNotRetry(t *testing.T) {
	f := newFixture(t)
	f.obs.stopFailures = 1

	f.machine.OnFrame(playingFrame())
	f.obs.recording = false
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(1)
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

// OBS ended the output first (an encode error, or the user in the OBS window), but the file it closed
// is still this recording's.
func TestAStopFailureAfterOBSStoppedTheOutputItselfKeepsTheFileItReported(t *testing.T) {
	f := newFixture(t)
	f.obs.stopFailures = 1

	f.machine.OnFrame(playingFrame())
	f.obs.recording = false
	f.obs.lastStoppedPath = `C:\videos\stopped-by-obs.mkv`
	f.machine.OnFrame(postGameFrame())

	f.wantState(StateIdle)
	f.wantStops(1)
	rows := f.matches()
	if len(rows) != 1 || rows[0].VideoPath != `C:\videos\stopped-by-obs.mkv` {
		t.Fatalf("rows = %+v", rows)
	}
	if f.machine.HasPendingOrphanedStop() {
		t.Error("nothing is left to retry")
	}
}

// Both paths flip to STOPPING before any side effect, so exactly one stop and one row result however
// the race goes. Under -race this also proves the session is never touched unguarded.
func TestConcurrentForceFinalizeAndPostGameFinalizeExactlyOnce(t *testing.T) {
	for range 25 {
		f := newFixture(t)
		f.machine.OnFrame(playingFrame())
		f.wantState(StateRecording)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			f.machine.ForceFinalize()
		})
		wg.Go(func() {
			<-start
			f.machine.OnFrame(postGameFrame())
		})
		close(start)

		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("deadlock: the two finalizes never finished")
		}

		f.wantState(StateIdle)
		f.wantStops(1)
		if rows := f.matches(); len(rows) != 1 {
			t.Fatalf("rows = %d, want exactly one", len(rows))
		}
	}
}

// The GSI goroutine, the watchdog and the manual stop all drive the machine at once. The state must
// come out consistent, with one row per recording that finalized, and nothing left hanging.
func TestFramesWatchdogAndManualStopRaceWithoutCorruptingTheMachine(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) {
		o.recordStatus = &RecordOutputStatus{Active: true, DurationMs: int64Ptr(1_000), OutputBytes: int64Ptr(100)}
	})
	const frames = 200

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range frames {
			switch {
			case i%50 == 49:
				f.machine.OnFrame(postGameFrame())
			default:
				f.machine.OnFrame(frame().state(inProgress).kills(i).build())
			}
		}
	})
	wg.Go(func() {
		for range frames {
			f.machine.SuperviseRecording()
			f.machine.ReleaseIdleAudio()
			f.machine.RetryOrphanedStop()
		}
	})
	wg.Go(func() {
		for range frames / 4 {
			f.machine.ForceFinalize()
			time.Sleep(time.Millisecond)
		}
	})
	wg.Go(func() {
		for range frames {
			_ = f.machine.State()
			_ = f.machine.HasPendingOrphanedStop()
		}
	})
	wg.Wait()

	f.machine.ForceFinalize()
	f.wantState(StateIdle)
	if f.machine.session != nil {
		t.Fatalf("session = %+v, want none", f.machine.session)
	}
	if got, want := len(f.matches()), f.obs.stops(); got != want {
		t.Fatalf("rows = %d, stops = %d: every stop must leave exactly one row", got, want)
	}
	if sessions := f.unfinished(); len(sessions) != 0 {
		t.Fatalf("sessions = %+v, want every journal closed", sessions)
	}
}

func TestStateIsReadableWithoutWaitingForABlockingStart(t *testing.T) {
	f := newFixture(t)
	release := make(chan struct{})
	entered := make(chan struct{})
	f.obs.duringStart = func() {
		close(entered)
		<-release
	}

	done := make(chan struct{})
	go func() {
		f.machine.OnFrame(playingFrame())
		close(done)
	}()
	<-entered

	read := make(chan State, 1)
	go func() {
		_ = f.machine.HasPendingOrphanedStop()
		read <- f.machine.State()
	}()
	select {
	case state := <-read:
		if state != StateArmed {
			t.Fatalf("state = %v, want armed", state)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a status read blocked behind the start")
	}

	close(release)
	<-done
	f.wantState(StateRecording)
}

func TestDeleteIfEmptyOnlyTouchesEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.mkv")
	full := filepath.Join(dir, "full.mkv")
	os.WriteFile(empty, nil, 0o644)
	os.WriteFile(full, []byte("frames"), 0o644)

	deleteIfEmpty(empty, quietLog())
	deleteIfEmpty(full, quietLog())
	deleteIfEmpty("", quietLog())

	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Errorf("empty file: %v", err)
	}
	if _, err := os.Stat(full); err != nil {
		t.Errorf("file with bytes: %v", err)
	}
}

// The clipper gets the kills only, at their live offsets, with the unfloored duration to clamp to.
func TestAFinalizedRecordingOffersItsKillsToTheAutoClipper(t *testing.T) {
	f := newFixture(t)
	const anchor = int64(2_000_000_000_000)
	finalize := anchor + 300_750_000_000
	machine := f.newMachine(steppingClock(func(read int) int64 {
		if read == 0 {
			return anchor
		}
		return finalize
	}, wallNow))

	machine.OnFrame(frame().mono(anchor).state(inProgress).hero("npc_dota_hero_lina").kills(0).deaths(0).assists(0).build())
	machine.OnFrame(frame().mono(anchor + 100*1_000_000_000).state(inProgress).hero("npc_dota_hero_lina").kills(1).deaths(0).assists(0).build())
	machine.OnFrame(frame().mono(anchor + 150*1_000_000_000).state(inProgress).hero("npc_dota_hero_lina").kills(1).deaths(1).assists(0).build())
	machine.OnFrame(frame().mono(anchor + 250*1_000_000_000).state(inProgress).hero("npc_dota_hero_lina").kills(2).deaths(1).assists(0).build())
	if len(f.clipper.recorded()) != 0 {
		t.Fatal("the clipper was asked before the recording was saved")
	}
	machine.OnFrame(postGameFrame())

	calls := f.clipper.recorded()
	if len(calls) != 1 {
		t.Fatalf("clipper calls = %d, want 1", len(calls))
	}
	call := calls[0]
	if call.matchRowID != f.matches()[0].ID {
		t.Errorf("match row = %d, want %d", call.matchRowID, f.matches()[0].ID)
	}
	if len(call.kills) != 2 || math.Abs(call.kills[0]-100) > 0.001 || math.Abs(call.kills[1]-250) > 0.001 {
		t.Errorf("kills = %v, want the two kill offsets and not the death", call.kills)
	}
	if math.Abs(call.durationClampS-300.75) > 0.001 {
		t.Errorf("duration clamp = %v, want the unfloored 300.75", call.durationClampS)
	}
}

func TestAMachineWithoutAnAutoClipperStillFinalizes(t *testing.T) {
	f := newFixture(t)
	machine := New(Options{
		Recorder: f.obs,
		Thumbs:   f.thumbs,
		Store:    f.store,
		Settings: f.settings,
		Clock:    clock.New(f.nanos.Load, wallNow),
		Logger:   slog.New(slog.NewTextHandler(f.logs, nil)),
	})

	machine.OnFrame(frame().state(inProgress).hero("npc_dota_hero_lina").kills(0).deaths(0).assists(0).build())
	machine.OnFrame(postGameFrame())

	if len(f.matches()) != 1 || machine.State() != StateIdle {
		t.Fatalf("matches = %d, state = %v", len(f.matches()), machine.State())
	}
}
