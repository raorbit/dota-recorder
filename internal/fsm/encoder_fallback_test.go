package fsm

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

// A hardware encoder OBS offers but can't open: OBS accepts every StartRecord and never starts the
// output, before and after a restart. The machine restarts OBS on the first such start; once a second
// run of OBS in a row fails the same way, it first asks the encoder fallback to switch an auto-picked
// hardware encoder to x264, so the OBS that restart relaunches records with x264. An encoder whose
// driver crashes OBS instead gets x264 at the first crash, with no restart.

type restarterFunc func(reason string) bool

func (f restarterFunc) RestartOBS(reason string) bool { return f(reason) }

type fallbackFunc func() bool

func (f fallbackFunc) FallBackToX264() bool { return f() }

// crashingOBS is the fake OBS whose unconfirmed starts can end with that OBS gone, as the controller
// reports a start whose OBS exited during the wait.
type crashingOBS struct {
	*fakeOBS
	crashes bool
}

func (o *crashingOBS) StartRecording() error {
	err := o.fakeOBS.StartRecording()
	if o.crashes && errors.Is(err, ErrStartNotConfirmed) {
		return fmt.Errorf("%w: %w", ErrStartNotConfirmed, ErrOBSExitedDuringStart)
	}
	return err
}

type fallbackFixture struct {
	*fixture
	rec *crashingOBS
	// asked is the restarts and encoder fallbacks the machine asked for, in order.
	asked []string
	// switches is what the fallback answers. False models a Settings pick it keeps, or x264 already.
	switches bool
	// restarts is what the healer answers. True ends OBS and the supervisor relaunches it: a new
	// process, reached over a new connection. False models a restart it refuses, since it spaces
	// restarts out.
	restarts bool
}

func newFallbackFixture(t *testing.T) *fallbackFixture {
	t.Helper()
	f := &fallbackFixture{fixture: newFixture(t), switches: true, restarts: true}
	f.rec = &crashingOBS{fakeOBS: f.obs}
	f.machine = New(Options{
		Recorder:  f.rec,
		Thumbs:    f.thumbs,
		Store:     f.store,
		Settings:  f.settings,
		Publisher: f.events,
		Clock:     clock.New(f.nanos.Load, func() int64 { return time.Now().UnixMilli() }),
		Restarter: restarterFunc(func(string) bool {
			f.asked = append(f.asked, "restart")
			if f.restarts {
				f.relaunchOBS()
			}
			return f.restarts
		}),
		EncoderFallback: fallbackFunc(func() bool {
			f.asked = append(f.asked, "x264")
			return f.switches
		}),
		Logger: quietLog(),
	})
	return f
}

// relaunchOBS models the OBS that was running exiting and a new one answering over a new connection.
func (f *fallbackFixture) relaunchOBS() {
	f.obs.epoch++
}

func (f *fallbackFixture) playingMatch(matchID int64) gsi.Frame {
	return frame().state(inProgress).activity("playing").matchID(matchID).mono(f.nanos.Load()).build()
}

func (f *fallbackFixture) wantAsked(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.asked, want) {
		f.t.Fatalf("asked = %q, want %q", f.asked, want)
	}
}

func TestASecondRunOfOBSThatNeverStartsSwitchesToX264BeforeTheRestart(t *testing.T) {
	f := newFallbackFixture(t)
	f.obs.startNotConfirmed = true

	f.machine.OnFrame(f.playing())
	f.wantAsked("restart") // a first one is a plain restart

	f.machine.OnFrame(f.playing())
	// The profile is switched before the restart, whose relaunch reads it as it comes up.
	f.wantAsked("restart", "x264", "restart")
	f.wantState(StateIdle)

	// The relaunched OBS opens x264 and records.
	f.obs.startNotConfirmed = false
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

func TestAStartThatRecordsStartsTheCountOver(t *testing.T) {
	f := newFallbackFixture(t)
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playing())
	f.obs.startNotConfirmed = false
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
	f.machine.OnFrame(f.postGame())
	f.wantState(StateIdle)

	// The next match's failed start follows one that recorded, so it's a first one again.
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playingMatch(healingMatch + 1))

	f.wantAsked("restart", "restart")
}

// The fallback keeps a Settings pick, so the starts go on failing. The user may set the encoder to
// Auto meanwhile, so it's asked again, but not on every failure.
func TestStartsThatKeepFailingAskEverySecondRunNotOnEveryFailure(t *testing.T) {
	f := newFallbackFixture(t)
	f.switches = false
	f.obs.startNotConfirmed = true

	for range 4 {
		f.machine.OnFrame(f.playing())
	}

	f.wantAsked("restart", "x264", "restart", "restart", "x264", "restart")
}

// Each OBS fails many times before the healer, which spaces restarts out, lets one through. A declined
// ask must not let that same OBS start the next streak.
func TestAfterAnAskTheRunThatAskedCountsNoMoreSoTheNextAskTakesTwoNewRuns(t *testing.T) {
	f := newFallbackFixture(t)
	f.switches = false
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playing()) // the first OBS: one, restarted
	f.restarts = false
	f.machine.OnFrame(f.playing()) // the second OBS: two, so it asks; the restart is refused
	f.machine.OnFrame(f.playing()) // the second OBS again
	f.restarts = true
	f.machine.OnFrame(f.playing()) // the second OBS again, and its restart goes through
	f.wantAsked("restart", "x264", "restart", "restart", "restart")

	f.restarts = false
	f.machine.OnFrame(f.playing()) // the third OBS: one of a new streak
	f.machine.OnFrame(f.playing())
	f.restarts = true
	f.machine.OnFrame(f.playing())
	// The third OBS is the first of a new streak, however often it fails.
	f.wantAsked("restart", "x264", "restart", "restart", "restart", "restart", "restart", "restart")

	f.machine.OnFrame(f.playing()) // the fourth OBS: two, so it asks again
	f.wantAsked("restart", "x264", "restart", "restart", "restart", "restart", "restart", "restart", "x264", "restart")
}

// OBS rejecting the request, or not answering it, says nothing about the encoder.
func TestOtherStartFailuresNeitherCountNorStartTheCountOver(t *testing.T) {
	f := newFallbackFixture(t)
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playing())
	f.obs.startNotConfirmed = false
	f.obs.startFails = true
	f.machine.OnFrame(f.playing())
	f.wantAsked("restart")

	f.obs.startFails = false
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playing())

	f.wantAsked("restart", "x264", "restart")
}

// A dialog left open fails every start until OBS is restarted, and the healer spaces restarts out, so
// the same OBS keeps failing in the meantime.
func TestTheSameOBSFailingAgainAfterARefusedRestartIsNoFreshOBSFailing(t *testing.T) {
	f := newFallbackFixture(t)
	f.restarts = false
	f.obs.startNotConfirmed = true

	for range 3 {
		f.machine.OnFrame(f.playing())
	}
	f.wantAsked("restart", "restart", "restart")

	// A restart goes through at last, and the OBS it relaunches fails the same way.
	f.restarts = true
	f.machine.OnFrame(f.playing())
	f.machine.OnFrame(f.playing())

	f.wantAsked("restart", "restart", "restart", "restart", "x264", "restart")
}

// OBS run on demand: Dota closed, OBS went idle and was stopped, and the next session's OBS fails too.
// No heal ended the first one, but it's another run, reached over another connection.
func TestAnOBSRelaunchedWithoutAHealIsAnotherRun(t *testing.T) {
	f := newFallbackFixture(t)
	f.restarts = false
	f.obs.startNotConfirmed = true
	f.machine.OnFrame(f.playing())
	f.machine.OnFrame(f.playing())
	f.wantAsked("restart", "restart")

	f.relaunchOBS()
	f.machine.OnFrame(f.playing())

	f.wantAsked("restart", "restart", "x264", "restart")
}

func TestWithoutAFallbackTheMachineStillRestartsOBS(t *testing.T) {
	f := newFixture(t)
	f.obs.startNotConfirmed = true

	for range 3 {
		f.machine.OnFrame(f.playing())
		f.obs.epoch++
	}

	if got := f.restarter.count(); got != 3 {
		t.Fatalf("restarts = %d", got)
	}
}

// A driver that crashes OBS in the encoder's setup: the OBS that took the start exits during the wait,
// and the supervisor relaunches it. A heal would only end that fresh relaunch and spend one more of the
// few relaunches the supervisor allows a crashing OBS.
func TestAnOBSThatCrashesStartingTheRecordingGetsX264AtOnceAndNoRestart(t *testing.T) {
	f := newFallbackFixture(t)
	f.obs.startNotConfirmed = true
	f.rec.crashes = true

	f.machine.OnFrame(f.playing())
	f.wantAsked("x264") // at the first crash, and no restart
	f.wantState(StateIdle)

	// The relaunch read the profile before the switch, so it crashes the same way.
	f.relaunchOBS()
	f.machine.OnFrame(f.playing())
	f.wantAsked("x264", "x264")

	// The relaunch after it loads x264 and records.
	f.relaunchOBS()
	f.rec.crashes = false
	f.obs.startNotConfirmed = false
	f.machine.OnFrame(f.playing())
	f.wantState(StateRecording)
}

// An encoder picked in Settings is kept, so OBS keeps crashing. Only the supervisor relaunches it then,
// and it stops after a few crashes in a row.
func TestCrashesThatGoOnNeverAskForARestartWhateverTheFallbackSays(t *testing.T) {
	f := newFallbackFixture(t)
	f.switches = false
	f.obs.startNotConfirmed = true
	f.rec.crashes = true

	for range 3 {
		f.machine.OnFrame(f.playing())
		f.relaunchOBS()
	}

	f.wantAsked("x264", "x264", "x264")
}

// The OBS relaunched after a crash failing without crashing is a first run of a streak: a dialog it
// opened is cleared by the heal, and only a second fresh OBS failing points at the encoder again.
func TestAStartThatFailsAfterACrashIsTheFirstOfANewStreak(t *testing.T) {
	f := newFallbackFixture(t)
	f.switches = false
	f.obs.startNotConfirmed = true
	f.rec.crashes = true
	f.machine.OnFrame(f.playing())
	f.relaunchOBS()

	f.rec.crashes = false
	f.machine.OnFrame(f.playing())
	f.wantAsked("x264", "restart")

	f.machine.OnFrame(f.playing())
	f.wantAsked("x264", "restart", "x264", "restart")
}
