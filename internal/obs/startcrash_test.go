package obs

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/fsm"
)

// Some drivers crash OBS when it opens the encoder, which it does as it starts the output. The start
// must then say its OBS is gone, so the state machine doesn't heal the relaunch, and say it as soon as
// the supervisor sees the exit rather than at the end of the wait, so the encoder switch lands while
// the relaunch is still coming up.
func TestAStartWhoseOBSExitsDuringTheWaitSaysSoAtOnceAndStopsNothing(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.startConfirmWait = startConfirmTimeout
	f.client.onStart = func() error {
		time.AfterFunc(20*time.Millisecond, f.controller.NoteOBSExited)
		return nil
	}

	began := time.Now()
	err := f.controller.StartRecording()

	if !errors.Is(err, fsm.ErrStartNotConfirmed) || !errors.Is(err, fsm.ErrOBSExitedDuringStart) {
		t.Fatalf("err = %v, want a start not confirmed because its OBS exited", err)
	}
	if waited := time.Since(began); waited > startConfirmTimeout/3 {
		t.Fatalf("waited %v for an OBS that had exited", waited)
	}
	if got := f.client.count("StopRecord"); got != 0 {
		t.Fatalf("StopRecord calls = %d, want none to an OBS that is gone", got)
	}
}

// An exit seen before the start belongs to an OBS that is gone already. The one that took this start
// is up, and its silence is the usual unconfirmed start that a heal may fix.
func TestAnExitBeforeTheStartDoesNotMarkTheStartsOBSAsGone(t *testing.T) {
	f := newControllerFixture(t, nil)
	f.controller.startConfirmWait = 20 * time.Millisecond
	f.controller.NoteOBSExited()

	err := f.controller.StartRecording()

	if !errors.Is(err, fsm.ErrStartNotConfirmed) || errors.Is(err, fsm.ErrOBSExitedDuringStart) {
		t.Fatalf("err = %v, want a plain unconfirmed start", err)
	}
	if got := f.client.count("StopRecord"); got != 1 {
		t.Fatalf("StopRecord calls = %d, want the cleanup stop", got)
	}
}

// The exit must reach the controller before the relaunch is spawned, or a start waiting on the dead OBS
// would only hear of it once the relaunch was up.
func TestTheManagerPassesAnExitOnBeforeItRelaunchesOBS(t *testing.T) {
	f := newManagerFixture(t)
	var mu sync.Mutex
	var spawnedAtExit []int
	f.manager.opts.OnUnexpectedExit = func() {
		// Long enough for a relaunch already set off to have spawned.
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		spawnedAtExit = append(spawnedAtExit, f.spawner.count())
	}
	f.game.Store(true)
	f.manager.demand.Tick()
	waitFor(t, "the launch", func() bool { return f.spawner.count() == 1 })
	waitFor(t, "the launch to finish", func() bool { return !f.manager.relauncher.IsLaunching() })

	f.spawner.child(0).exit(1)

	waitFor(t, "the relaunch", func() bool { return f.spawner.count() == 2 })
	mu.Lock()
	defer mu.Unlock()
	if len(spawnedAtExit) != 1 || spawnedAtExit[0] != 1 {
		t.Fatalf("OBS processes spawned when the exit was passed on = %v, want [1]", spawnedAtExit)
	}
}
