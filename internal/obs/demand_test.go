package obs

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/fsm"
	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

type fakeMachine struct {
	state   atomic.Int32
	pending atomic.Bool
}

func (m *fakeMachine) State() fsm.State             { return fsm.State(m.state.Load()) }
func (m *fakeMachine) HasPendingOrphanedStop() bool { return m.pending.Load() }

type demandFixture struct {
	demand  *Demand
	health  *Health
	machine *fakeMachine
	beat    *gsi.Heartbeat
	running atomic.Bool
	scans   atomic.Int64
	nanos   atomic.Int64
}

func newDemandFixture() *demandFixture {
	f := &demandFixture{health: &Health{}, machine: &fakeMachine{}}
	f.nanos.Store(int64(1_000_000 * time.Millisecond))
	clk := clock.New(f.nanos.Load, func() int64 { return 1 })
	f.beat = gsi.NewHeartbeat(clk)
	f.demand = newDemand(f.beat, f.health, f.machine, func() bool {
		f.scans.Add(1)
		return f.running.Load()
	}, clk, quietLog())
	return f
}

func TestIdleWithNoGameIsNotWanted(t *testing.T) {
	if newDemandFixture().demand.IsWanted() {
		t.Fatal("expected not wanted")
	}
}

func TestWantedWhileTheGameProcessRuns(t *testing.T) {
	f := newDemandFixture()
	f.running.Store(true)

	if !f.demand.IsWanted() {
		t.Fatal("expected wanted")
	}
}

func TestTheProcessScanIsCachedBetweenPolls(t *testing.T) {
	f := newDemandFixture()

	f.demand.IsWanted()
	f.demand.IsWanted()
	if f.scans.Load() != 1 {
		t.Fatalf("scans = %d", f.scans.Load())
	}

	f.nanos.Add(int64(processScanCache))
	f.running.Store(true)
	if !f.demand.IsWanted() || f.scans.Load() != 2 {
		t.Fatalf("scans = %d", f.scans.Load())
	}
}

func TestWantedWhileARecentAuthorizedFrameSaysDotaIsUp(t *testing.T) {
	f := newDemandFixture()
	f.beat.MarkAuthorized()

	if !f.demand.IsWanted() {
		t.Fatal("expected wanted")
	}
}

func TestAnOldFrameDoesNotKeepOBSUp(t *testing.T) {
	f := newDemandFixture()
	f.beat.MarkAuthorized()
	f.nanos.Add(int64(gsiRecentMS+1_000) * int64(time.Millisecond))

	if f.demand.IsWanted() {
		t.Fatal("expected not wanted")
	}
}

func TestWantedWhileAMatchArmsOrRecords(t *testing.T) {
	f := newDemandFixture()
	f.machine.state.Store(int32(fsm.StateArmed))

	if !f.demand.IsWanted() {
		t.Fatal("expected wanted")
	}
}

func TestWantedWhileOBSHasAnActiveOutput(t *testing.T) {
	f := newDemandFixture()
	f.health.SetRecording(true)

	if !f.demand.IsWanted() {
		t.Fatal("expected wanted")
	}
}

func TestWantedWhileAStopFailedOutputIsBeingRetried(t *testing.T) {
	f := newDemandFixture()
	f.machine.pending.Store(true)

	if !f.demand.IsWanted() {
		t.Fatal("expected wanted")
	}
}

func TestATouchKeepsOBSWantedForTheLease(t *testing.T) {
	f := newDemandFixture()
	f.demand.Touch()

	f.nanos.Add(int64(demandLease - time.Millisecond))
	if !f.demand.IsWanted() {
		t.Fatal("expected wanted inside the lease")
	}

	f.nanos.Add(int64(time.Millisecond))
	if f.demand.IsWanted() {
		t.Fatal("expected not wanted after the lease")
	}
}

// pollSilentFor asks every 3 s for span, as the shell's status poll does, and returns the last answer.
func (f *demandFixture) pollSilentFor(span time.Duration) bool {
	silent := f.demand.GameIsSilent()
	for elapsed := time.Duration(0); elapsed < span; elapsed += 3 * time.Second {
		f.nanos.Add(int64(3 * time.Second))
		silent = f.demand.GameIsSilent()
	}
	return silent
}

func TestADotaThatSendsNothingIsSilentAfterAWhile(t *testing.T) {
	f := newDemandFixture()
	if f.pollSilentFor(time.Hour) {
		t.Fatal("silent with no game running")
	}

	f.running.Store(true)
	if f.pollSilentFor(gameSilentAfter - 3*time.Second) {
		t.Fatal("silent while Dota may still be loading")
	}
	if !f.pollSilentFor(6 * time.Second) {
		t.Fatal("expected silent")
	}

	f.beat.MarkAuthorized()
	if f.pollSilentFor(time.Hour) {
		t.Fatal("silent in a run that sent a frame")
	}
}

func TestEachRunOfDotaHasToBeHeardAgain(t *testing.T) {
	f := newDemandFixture()
	f.running.Store(true)
	f.beat.MarkAuthorized()
	f.pollSilentFor(time.Minute)

	f.running.Store(false)
	f.pollSilentFor(time.Minute)
	f.running.Store(true)
	if f.pollSilentFor(gameSilentAfter - 3*time.Second) {
		t.Fatal("the new run was given no time to load")
	}
	if !f.pollSilentFor(6 * time.Second) {
		t.Fatal("expected the new run, which sent nothing, to be silent")
	}

	f.running.Store(false)
	if f.pollSilentFor(3 * time.Second) {
		t.Fatal("still silent with Dota closed")
	}
}

// The heartbeat the cfg asks for, and nothing else, is what a Dota left in its menu sends.
func TestADotaLeftInItsMenuIsNotSilent(t *testing.T) {
	f := newDemandFixture()
	f.running.Store(true)
	for range 60 {
		if f.pollSilentFor(9 * time.Second) {
			t.Fatal("silent between two heartbeats")
		}
		f.beat.MarkAuthorized()
	}
	if f.scans.Load() > 5 {
		t.Fatalf("scans = %d, want none while Dota is heard from", f.scans.Load())
	}
}

// The status is read several ways at once, and none of them may scan on its own.
func TestTheSilenceCheckSharesTheCachedScan(t *testing.T) {
	f := newDemandFixture()
	f.running.Store(true)

	f.demand.IsWanted()
	f.demand.GameIsSilent()
	f.demand.GameIsSilent()
	if f.scans.Load() != 1 {
		t.Fatalf("scans = %d, want one", f.scans.Load())
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) warningsContaining(text string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, line := range strings.Split(b.buf.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, text) {
			n++
		}
	}
	return n
}

const testOBSExe = `C:\Users\me\AppData\Local\dota-recorder\obs\bin\64bit\obs64.exe`

type healerFixture struct {
	healer  *Healer
	killed  []string
	running int
	nanos   atomic.Int64
	logs    *lockedBuffer
}

func newHealerFixture() *healerFixture {
	f := &healerFixture{running: 1, logs: &lockedBuffer{}}
	f.nanos.Store(1_000_000_000_000)
	f.healer = newHealer(testOBSExe, func(exe string, _ time.Duration) (int, error) {
		f.killed = append(f.killed, exe)
		return f.running, nil
	}, clock.New(f.nanos.Load, func() int64 { return 0 }), slog.New(slog.NewTextHandler(f.logs, nil)))
	return f
}

func (f *healerFixture) advance(d time.Duration) { f.nanos.Add(int64(d)) }

func TestARestartEndsOnlyThisAppsOBS(t *testing.T) {
	f := newHealerFixture()

	if !f.healer.RestartOBS("test") {
		t.Fatal("expected a restart")
	}
	if len(f.killed) != 1 || f.killed[0] != testOBSExe {
		t.Fatalf("killed = %v", f.killed)
	}
}

func TestRestartsAreSpacedOutAndCappedPerHour(t *testing.T) {
	f := newHealerFixture()

	if !f.healer.RestartOBS("1") {
		t.Fatal("first")
	}
	if f.healer.RestartOBS("too soon") {
		t.Fatal("too soon")
	}
	f.advance(healerMinInterval)
	if !f.healer.RestartOBS("2") {
		t.Fatal("second")
	}
	f.advance(healerMinInterval)
	if !f.healer.RestartOBS("3") {
		t.Fatal("third")
	}
	f.advance(healerMinInterval)
	if f.healer.RestartOBS("over the cap") {
		t.Fatal("a GPU that stays dead is left alone")
	}
	if len(f.killed) != 3 {
		t.Fatalf("killed = %d", len(f.killed))
	}

	f.advance(healerWindow)
	if !f.healer.RestartOBS("4") {
		t.Fatal("healing should resume")
	}
}

func TestRefusalsDontFloodTheLog(t *testing.T) {
	f := newHealerFixture()
	f.healer.RestartOBS("1")
	f.healer.RestartOBS("too soon")
	for range healerMaxPerWindow - 1 {
		f.advance(healerMinInterval)
		f.healer.RestartOBS("again")
	}
	f.advance(healerMinInterval)
	for range 5 {
		if f.healer.RestartOBS("over the cap") {
			t.Fatal("expected a refusal")
		}
		f.advance(5 * time.Second)
	}
	if got := f.logs.warningsContaining("this hour"); got != 1 {
		t.Fatalf("cap warnings = %d", got)
	}
	if got := f.logs.warningsContaining("moments ago"); got != 0 {
		t.Fatalf("routine refusals warned %d times", got)
	}

	f.advance(healerWindow)
	for range healerMaxPerWindow {
		if !f.healer.RestartOBS("again") {
			t.Fatal("expected a restart")
		}
		f.advance(healerMinInterval)
	}
	if f.healer.RestartOBS("over the cap again") {
		t.Fatal("expected a refusal")
	}
	if got := f.logs.warningsContaining("this hour"); got != 2 {
		t.Fatalf("cap warnings = %d", got)
	}
}

func TestACallThatEndsNothingBacksOffTheRescanAndWarnsOncePerEpisode(t *testing.T) {
	f := newHealerFixture()
	f.running = 0
	if f.healer.RestartOBS("probe 1") {
		t.Fatal("expected false")
	}
	for range 5 {
		f.advance(5 * time.Second)
		if f.healer.RestartOBS("probe") {
			t.Fatal("expected false")
		}
	}
	if len(f.killed) != 1 {
		t.Fatalf("scans = %d, want none inside the back-off", len(f.killed))
	}

	f.advance(healerNoProcessRetry)
	if f.healer.RestartOBS("probe after back-off") {
		t.Fatal("expected false")
	}
	if len(f.killed) != 2 {
		t.Fatalf("scans = %d", len(f.killed))
	}
	if got := f.logs.warningsContaining("no process is running"); got != 1 {
		t.Fatalf("warnings = %d", got)
	}

	f.advance(healerNoProcessRetry)
	f.running = 1
	if !f.healer.RestartOBS("real") {
		t.Fatal("expected a restart")
	}
	f.running = 0
	f.advance(healerMinInterval)
	if f.healer.RestartOBS("gone again") {
		t.Fatal("expected false")
	}
	if got := f.logs.warningsContaining("no process is running"); got != 2 {
		t.Fatalf("warnings = %d", got)
	}
}

func TestNoRunningOBSReportsNothingRestarted(t *testing.T) {
	f := newHealerFixture()
	f.running = 0

	if f.healer.RestartOBS("test") {
		t.Fatal("expected false")
	}
}

func TestACallThatEndsNothingSpendsNoCooldownOrBudget(t *testing.T) {
	f := newHealerFixture()
	f.running = 0
	for range healerMaxPerWindow + 1 {
		if f.healer.RestartOBS("nothing running") {
			t.Fatal("expected false")
		}
		f.advance(healerNoProcessRetry)
	}

	f.running = 1
	if !f.healer.RestartOBS("real") {
		t.Fatal("no cooldown from the no-op calls")
	}
	for range healerMaxPerWindow - 1 {
		f.advance(healerMinInterval)
		if !f.healer.RestartOBS("real") {
			t.Fatal("the no-op calls used none of the budget")
		}
	}
}

type fakeConnector struct {
	connected  bool
	ensures    int
	configures int
	configErrs []error
}

func (c *fakeConnector) EnsureConnected() bool {
	c.ensures++
	return c.connected
}

func (c *fakeConnector) ConfigureScene() error {
	c.configures++
	if len(c.configErrs) > 0 {
		err := c.configErrs[0]
		c.configErrs = c.configErrs[1:]
		return err
	}
	return nil
}

type fakeWanted struct{ wanted bool }

func (w *fakeWanted) IsWanted() bool { return w.wanted }

func newScheduler(obs *fakeConnector, health *Health, wanted bool, publisher statusPublisher) *Scheduler {
	return NewScheduler(obs, health, &fakeWanted{wanted}, publisher, quietLog())
}

func TestConfiguresTheSceneOnTheConnectEdgeNotEveryTick(t *testing.T) {
	obs := &fakeConnector{}
	s := newScheduler(obs, &Health{}, true, nil)

	s.Tick()
	if obs.configures != 0 {
		t.Fatalf("configures = %d while not connected", obs.configures)
	}

	obs.connected = true
	s.Tick()
	if obs.configures != 1 {
		t.Fatalf("configures = %d", obs.configures)
	}

	s.Tick()
	if obs.configures != 1 {
		t.Fatalf("configures = %d, want no reconfigure every tick", obs.configures)
	}

	obs.connected = false
	s.Tick()
	obs.connected = true
	s.Tick()
	if obs.configures != 2 {
		t.Fatalf("configures = %d, want a new edge configured", obs.configures)
	}
}

func TestRetriesSceneSetupAfterAFailure(t *testing.T) {
	obs := &fakeConnector{connected: true, configErrs: []error{errors.New("boom")}}
	s := newScheduler(obs, &Health{}, true, nil)

	s.Tick()
	s.Tick()

	if obs.configures != 2 {
		t.Fatalf("configures = %d", obs.configures)
	}
}

func TestDoesNotTryToConnectToAnOnDemandOBSThatIsNotWanted(t *testing.T) {
	obs := &fakeConnector{}
	publisher := &countingPublisher{}
	s := newScheduler(obs, &Health{}, false, publisher)

	s.Tick()

	if obs.ensures != 0 {
		t.Fatalf("ensures = %d", obs.ensures)
	}
	if publisher.calls.Load() != 1 {
		t.Fatalf("status heartbeats = %d", publisher.calls.Load())
	}
}

func TestKeepsAConnectedOBSConnectedWhileItIsNoLongerWanted(t *testing.T) {
	obs := &fakeConnector{connected: true}
	health := &Health{}
	health.SetConnected(true)
	s := newScheduler(obs, health, false, nil)

	s.Tick()

	if obs.ensures != 1 {
		t.Fatalf("ensures = %d", obs.ensures)
	}
}
