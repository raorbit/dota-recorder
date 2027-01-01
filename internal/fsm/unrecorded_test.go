package fsm

import (
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

// at advances the clock to s seconds after the anchor and hands the machine a frame that arrived then.
func (f *fixture) at(s int64, b *frameBuilder) {
	f.nanos.Store(anchorNanos + s*1_000_000_000)
	f.machine.OnFrame(b.mono(f.nanos.Load()).build())
}

func (f *fixture) wantUnrecorded(reason StartFailure, matchID int64) {
	f.t.Helper()
	got := f.machine.Unrecorded()
	if got == nil || got.Reason != reason || got.MatchID != matchID {
		f.t.Fatalf("unrecorded = %+v, want match %d with %q", got, matchID, reason)
	}
}

func (f *fixture) wantNothingUnrecorded() {
	f.t.Helper()
	if got := f.machine.Unrecorded(); got != nil {
		f.t.Fatalf("unrecorded = %+v, want none", got)
	}
}

func TestALiveMatchThatCannotStartRecordingIsReported(t *testing.T) {
	cases := []struct {
		name   string
		breaks func(*fakeOBS)
		want   StartFailure
	}{
		{"OBS isn't there", func(o *fakeOBS) { o.connected = false }, OBSNotConnected},
		{"OBS has no scene", func(o *fakeOBS) { o.ready = false }, OBSNotReady},
		{"OBS can't render", func(o *fakeOBS) { o.renderBroken = true }, OBSNotRendering},
		{"OBS refuses the start", func(o *fakeOBS) { o.startFails = true }, OBSStartFailed},
		{"OBS never confirms the start", func(o *fakeOBS) { o.startNotConfirmed = true }, OBSStartFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.obs.set(tc.breaks)

			f.at(0, frame().matchID(111).state(heroSelection).noHero().activity(""))
			f.at(29, frame().matchID(111).state(strategyState))
			f.wantNothingUnrecorded()

			f.at(30, frame().matchID(111))
			f.wantUnrecorded(tc.want, 111)
		})
	}
}

func TestAnUnrecordedMatchClearsOnceItRecordsOrEnds(t *testing.T) {
	cases := []struct {
		name string
		then func(*fixture)
	}{
		{"the recording starts", func(f *fixture) {
			f.obs.set(func(o *fakeOBS) { o.connected = true })
			f.at(41, frame().matchID(111))
			f.wantState(StateRecording)
		}},
		{"the match ends", func(f *fixture) { f.at(41, frame().matchID(111).state(postGameState)) }},
		{"the player leaves for the menu", func(f *fixture) {
			f.at(41, frame().mapName("").state(gsi.UnknownState).noHero().activity("menu"))
		}},
		{"another match starts", func(f *fixture) { f.at(41, frame().matchID(222).state(heroSelection)) }},
		{"Dota closes", func(f *fixture) { f.advanceSeconds(30) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.obs.set(func(o *fakeOBS) { o.connected = false })
			f.at(0, frame().matchID(111))
			f.at(40, frame().matchID(111))
			f.wantUnrecorded(OBSNotConnected, 111)

			tc.then(f)
			f.wantNothingUnrecorded()
		})
	}
}

// The draft's phases that start no recording, and the heartbeats between them, don't end the match.
func TestAnUnrecordedMatchOutlastsTheFramesThatStartNothing(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) { o.connected = false })

	f.at(0, frame().state(heroSelection).noHero())
	f.at(20, frame().matchID(111).state("DOTA_GAMERULES_STATE_TEAM_SHOWCASE"))
	f.at(40, frame().mapName("").state(gsi.UnknownState).noHero().noPlayer().activity(""))
	f.advanceSeconds(20)
	f.wantUnrecorded(OBSNotConnected, 0)

	f.at(61, frame().matchID(111).state(preGameState))
	f.wantUnrecorded(OBSNotConnected, 111)
}

// A start that fails gets OBS restarted, so what the user hears mustn't change with every relaunch.
func TestAFailedStartIsStillTheReasonWhileOBSRestarts(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) { o.startNotConfirmed = true })
	f.at(0, frame().matchID(111))

	f.obs.set(func(o *fakeOBS) { o.connected = false })
	f.at(35, frame().matchID(111))
	f.wantUnrecorded(OBSStartFailed, 111)
}

func TestAMatchThatDotaDropsRightAwayIsNotReported(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) { o.connected = false })
	f.at(0, frame().matchID(111))
	f.at(10, frame().matchID(111))

	f.advanceSeconds(25)
	f.wantNothingUnrecorded()
}

func TestAMatchLeftUnrecordedOnPurposeIsNotReported(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) { o.connected = false })

	f.at(0, frame().heroDemo())
	f.at(60, frame().heroDemo())
	f.wantNothingUnrecorded()

	// Turning demo recording off while one waits ends the wait.
	f.enableDemoRecording()
	f.at(61, frame().heroDemo())
	f.at(100, frame().heroDemo())
	f.wantUnrecorded(OBSNotConnected, 0)
	f.disableDemoRecording()
	f.at(101, frame().heroDemo())
	f.wantNothingUnrecorded()
}

// The status is polled while a start blocks, and must neither wait for it nor lose the match.
func TestTheUnrecordedMatchIsReadWhileAStartBlocks(t *testing.T) {
	f := newFixture(t)
	f.obs.set(func(o *fakeOBS) { o.startNotConfirmed = true })
	f.at(0, frame().matchID(111))
	f.at(30, frame().matchID(111))

	asked := false
	f.obs.set(func(o *fakeOBS) {
		o.duringStart = func() {
			asked = true
			f.advanceSeconds(15)
			f.wantUnrecorded(OBSStartFailed, 111)
		}
	})
	f.at(31, frame().matchID(111))
	if !asked {
		t.Fatal("no second start was tried")
	}
}
