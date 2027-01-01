package shell

import (
	"strings"
	"testing"
	"time"
)

type toast struct {
	id, title, body string
}

// notifierHarness feeds a notifier one reading per poll, on a clock the test controls.
type notifierHarness struct {
	notifier *backgroundNotifier
	now      time.Time
	toasts   []toast
}

func newNotifierHarness() *notifierHarness {
	h := &notifierHarness{now: time.UnixMilli(1_000_000)}
	h.notifier = &backgroundNotifier{notify: func(id, title, body string) {
		h.toasts = append(h.toasts, toast{id, title, body})
	}}
	return h
}

func (h *notifierHarness) pollFor(span time.Duration, reading *StatusReading) {
	for elapsed := time.Duration(0); elapsed < span; elapsed += statusPollEvery {
		h.now = h.now.Add(statusPollEvery)
		h.notifier.onStatus(reading, h.now)
	}
}

var (
	idleReading     = &StatusReading{FSMState: "IDLE"}
	orphanedReading = &StatusReading{Recording: true, FSMState: "IDLE"}
	liveMatch       = &StatusReading{Recording: true, FSMState: "RECORDING"}
)

func lowDiskReading(observedAtMs int64) *StatusReading {
	return &StatusReading{FSMState: "IDLE", LowDisk: &LowDiskReading{FreeBytes: 2_500_000_000, ObservedAtMs: observedAtMs}}
}

func TestOrphanedRecordingIsOBSWritingWhileTheMachineIsNot(t *testing.T) {
	cases := []struct {
		name    string
		reading *StatusReading
		want    bool
	}{
		{"OBS recording, machine idle", orphanedReading, true},
		{"OBS recording, machine stopping", &StatusReading{Recording: true, FSMState: "STOPPING"}, true},
		{"a normal recording", liveMatch, false},
		{"OBS not recording", idleReading, false},
		{"no reading: the real state is unknown", nil, false},
	}
	for _, tc := range cases {
		if got := isOrphanedRecording(tc.reading); got != tc.want {
			t.Errorf("%s: orphaned = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTheOrphanStreakFiresOnceAfterTheDelayAndRearmsWhenItClears(t *testing.T) {
	start := time.UnixMilli(5_000)
	var streak orphanStreak
	var fire bool

	streak, fire = streak.step(true, start)
	if fire {
		t.Fatal("fired on the first observation")
	}
	streak, fire = streak.step(true, start.Add(orphanNotifyDelay-time.Millisecond))
	if fire {
		t.Fatal("fired before the condition had held for the delay")
	}
	streak, fire = streak.step(true, start.Add(orphanNotifyDelay))
	if !fire {
		t.Fatal("did not fire once the condition had held for the delay")
	}
	streak, fire = streak.step(true, start.Add(10*orphanNotifyDelay))
	if fire {
		t.Fatal("fired twice in one streak")
	}

	streak, fire = streak.step(false, start.Add(11*orphanNotifyDelay))
	if fire || streak != (orphanStreak{}) {
		t.Fatalf("clearing left %+v, fire = %v", streak, fire)
	}
	later := start.Add(20 * orphanNotifyDelay)
	streak, _ = streak.step(true, later)
	if _, fire = streak.step(true, later.Add(orphanNotifyDelay)); !fire {
		t.Fatal("a later orphan did not notify again")
	}
}

func TestAnOrphanedRecordingIsToastedOnceAcrossManyPolls(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(orphanNotifyDelay-statusPollEvery, orphanedReading)
	if len(h.toasts) != 0 {
		t.Fatalf("toasted early: %+v", h.toasts)
	}
	h.pollFor(10*time.Minute, orphanedReading)

	if len(h.toasts) != 1 {
		t.Fatalf("toasts = %+v, want exactly one", h.toasts)
	}
	got := h.toasts[0]
	if got.id != orphanToastID || got.title != orphanTitle || !strings.Contains(got.body, "Open") {
		t.Fatalf("toast = %+v", got)
	}
}

func TestANormalRecordingNeverToasts(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(time.Hour, liveMatch)

	if len(h.toasts) != 0 {
		t.Fatalf("toasts = %+v", h.toasts)
	}
}

func TestTheOrphanStreakRestartsWhenItClearsOrTheRecorderGoesQuiet(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(orphanNotifyDelay-statusPollEvery, orphanedReading)
	h.pollFor(statusPollEvery, nil)
	h.pollFor(orphanNotifyDelay-statusPollEvery, orphanedReading)
	if len(h.toasts) != 0 {
		t.Fatalf("the streak survived a missing reading: %+v", h.toasts)
	}
	h.pollFor(2*statusPollEvery, orphanedReading)
	if len(h.toasts) != 1 {
		t.Fatalf("toasts = %d, want 1", len(h.toasts))
	}

	h.pollFor(statusPollEvery, idleReading)
	h.pollFor(orphanNotifyDelay+statusPollEvery, orphanedReading)
	if len(h.toasts) != 2 {
		t.Fatalf("toasts = %d, want 2: a later orphan notifies again", len(h.toasts))
	}
}

func TestALowDiskObservationIsToastedOnceHoweverOftenItIsRead(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(30*time.Minute, lowDiskReading(1))

	if len(h.toasts) != 1 {
		t.Fatalf("toasts = %+v, want exactly one", h.toasts)
	}
	got := h.toasts[0]
	if got.id != lowDiskToastID || got.title != lowDiskTitle || !strings.Contains(got.body, "2.5 GB") {
		t.Fatalf("toast = %+v", got)
	}
}

func TestANewLowDiskObservationIsRateLimited(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(statusPollEvery, lowDiskReading(1))
	h.pollFor(statusPollEvery, lowDiskReading(2))
	if len(h.toasts) != 1 {
		t.Fatalf("toasts = %d: a second check seconds later should be suppressed", len(h.toasts))
	}

	h.now = h.now.Add(diskNotifyDebounce)
	h.pollFor(statusPollEvery, lowDiskReading(3))
	if len(h.toasts) != 2 {
		t.Fatalf("toasts = %d: the next check after the window should notify", len(h.toasts))
	}
}

func TestAHealthyDriveNeverToastsAndALaterLowOneDoes(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(time.Hour, idleReading)
	if len(h.toasts) != 0 {
		t.Fatalf("toasts = %+v", h.toasts)
	}

	h.pollFor(statusPollEvery, lowDiskReading(1))
	h.pollFor(statusPollEvery, idleReading)
	h.now = h.now.Add(diskNotifyDebounce)
	h.pollFor(statusPollEvery, lowDiskReading(2))
	if len(h.toasts) != 2 {
		t.Fatalf("toasts = %d, want 2", len(h.toasts))
	}
}

// An observation stamped zero is still an observation, and the first one.
func TestTheFirstLowDiskObservationCountsWhateverItsTimestamp(t *testing.T) {
	h := newNotifierHarness()

	h.pollFor(statusPollEvery, lowDiskReading(0))

	if len(h.toasts) != 1 {
		t.Fatalf("toasts = %d, want 1", len(h.toasts))
	}
}

func TestTheLowDiskBodyIsWrittenForPeople(t *testing.T) {
	cases := map[int64]string{
		2_500_000_000:  "2.5 GB free",
		48_200_000_000: "48 GB free",
		3_000_000_000:  "3 GB free",
		0:              "0 GB free",
	}
	for free, prefix := range cases {
		if got := lowDiskBody(free); !strings.HasPrefix(got, prefix) {
			t.Errorf("lowDiskBody(%d) = %q, want it to start %q", free, got, prefix)
		}
		if !strings.Contains(lowDiskBody(free), "Recording stops when the drive is full") {
			t.Errorf("lowDiskBody(%d) = %q, want it to say that recording stops", free, lowDiskBody(free))
		}
	}
}
