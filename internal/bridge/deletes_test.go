package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

// An archive pass holds the maintenance lock through all its copies. These tests hold it the same way,
// from the test, to see what a delete asked for meanwhile does.

// holdLock takes lock as a storage pass would and returns what ends the pass. Cleanup ends it too, so
// a failing test never leaves the queue's worker stuck behind it.
func holdLock(t *testing.T, lock sync.Locker) (release func()) {
	t.Helper()
	lock.Lock()
	var once sync.Once
	release = func() { once.Do(lock.Unlock) }
	t.Cleanup(release)
	return release
}

// sendAsync sends a request on its own goroutine, so a test can tell one that answers from one that
// waits on the lock.
func (f *fixture) sendAsync(method, target string) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	req := httptest.NewRequest(method, target, nil)
	req.Header.Set(TokenHeader, testToken)
	go func() {
		rec := httptest.NewRecorder()
		f.server.ServeHTTP(rec, req)
		answered <- rec
	}()
	return answered
}

// answeredWithin fails the test when the request is still waiting after limit.
func answeredWithin(t *testing.T, answered <-chan *httptest.ResponseRecorder, limit time.Duration) *httptest.ResponseRecorder {
	t.Helper()
	select {
	case rec := <-answered:
		return rec
	case <-time.After(limit):
		t.Fatalf("no answer within %v: the request is waiting on the maintenance lock", limit)
		return nil
	}
}

// wantQueued fails the test unless the delete was answered 202 "queued".
func wantQueued(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	wantStatus(t, rec, http.StatusAccepted)
	if got := decode[map[string]string](t, rec)["outcome"]; got != "queued" {
		t.Fatalf("outcome = %q, want queued", got)
	}
}

// nextFrameOf reads the tap until a frame of the given type, skipping the status frames in between.
func nextFrameOf(t *testing.T, tap *session, kind string) hubFrame {
	t.Helper()
	deadline := time.After(hubTestTimeout)
	for {
		select {
		case raw := <-tap.frames:
			var frame hubFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatalf("frame is not JSON: %v (%q)", err, raw)
			}
			if frame.Type == kind {
				return frame
			}
		case <-deadline:
			t.Fatalf("no %s frame was sent", kind)
		}
	}
}

// noFrameOf fails the test when a frame of the given type arrives within a short wait.
func noFrameOf(t *testing.T, tap *session, kind string) {
	t.Helper()
	deadline := time.After(200 * time.Millisecond)
	for {
		select {
		case raw := <-tap.frames:
			var frame hubFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatalf("frame is not JSON: %v (%q)", err, raw)
			}
			if frame.Type == kind {
				t.Fatalf("unexpected %s frame: %s", kind, raw)
			}
		case <-deadline:
			return
		}
	}
}

// waitUntilIdle waits for the queue's worker to run out of deletes.
func waitUntilIdle(t *testing.T, q *DeleteQueue) {
	t.Helper()
	deadline := time.Now().Add(hubTestTimeout)
	for {
		q.mu.Lock()
		working := q.working
		q.mu.Unlock()
		if !working {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the queue's worker never ran out of deletes")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func matchDeletedOutcome(t *testing.T, frame hubFrame) (int64, string) {
	t.Helper()
	var payload struct {
		ID      int64  `json:"id"`
		Outcome string `json:"outcome"`
	}
	if err := json.Unmarshal(frame.Payload, &payload); err != nil {
		t.Fatalf("match.deleted payload: %v (%s)", err, frame.Payload)
	}
	return payload.ID, payload.Outcome
}

func TestAMatchDeleteThatCantGetTheLockIsQueuedAndDoneOnceItFrees(t *testing.T) {
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	video := f.storedFile("held.mp4", 3)
	id := f.insertMatch(store.NewMatch{VideoPath: video})
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), hubTestTimeout))

	if got := f.server.deletes.Pending(); !slices.Equal(got.MatchIDs, []int64{id}) || len(got.ClipIDs) != 0 {
		t.Fatalf("pending = %+v, want match %d", got, id)
	}
	// The window learns the row is being deleted from the next status.
	nextFrameOf(t, tap, "status")
	if !fileExists(video) || matchIsGone(t, f, id) {
		t.Fatal("the delete ran while a storage pass held the lock")
	}

	release()

	gotID, outcome := matchDeletedOutcome(t, nextFrameOf(t, tap, "match.deleted"))
	if gotID != id || outcome != "deleted" {
		t.Fatalf("match.deleted for %d (%s), want %d (deleted)", gotID, outcome, id)
	}
	if !matchIsGone(t, f, id) || fileExists(video) {
		t.Fatal("the queued delete didn't remove the row and its file")
	}
	if got := f.server.deletes.Pending(); len(got.MatchIDs) != 0 {
		t.Fatalf("pending = %+v after the delete was done", got)
	}
}

func TestAClipDeleteThatCantGetTheLockIsQueuedAndDoneOnceItFrees(t *testing.T) {
	f := newClipFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	video := f.storedFile("clip-held.mp4", 3)
	id := f.clipAt(video, "")
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/clips/%d", id)), hubTestTimeout))

	if got := f.server.deletes.Pending(); !slices.Equal(got.ClipIDs, []int64{id}) || len(got.MatchIDs) != 0 {
		t.Fatalf("pending = %+v, want clip %d", got, id)
	}
	release()

	nextFrameOf(t, tap, "clip.deleted")
	if !f.clipIsGone(id) || fileExists(video) {
		t.Fatal("the queued delete didn't remove the clip and its file")
	}
}

func TestADeleteAskedForWhileAnotherIsPendingIsAnsweredAtOnce(t *testing.T) {
	// Only the first waits on the lock: six that each waited would take every connection WebView2
	// opens to the bridge.
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	first := f.insertMatch(store.NewMatch{})
	second := f.insertMatch(store.NewMatch{})
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", first)), hubTestTimeout))
	f.server.deletes.lockWait = time.Minute
	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", second)), time.Second))

	if got := f.server.deletes.Pending().MatchIDs; !slices.Equal(got, []int64{first, second}) {
		t.Fatalf("pending = %v, want %v in the order they came", got, []int64{first, second})
	}
	release()
	waitUntilIdle(t, f.server.deletes)
	if !matchIsGone(t, f, first) || !matchIsGone(t, f, second) {
		t.Fatal("a queued delete never ran")
	}
}

func TestQueuedDeletesRunInTheOrderTheyCame(t *testing.T) {
	// The clip goes first, so the recording finds no clips and goes too rather than staying a stub.
	f := newClipFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	clipID := f.clipAt("", "")
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/clips/%d", clipID)), hubTestTimeout))
	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", f.matchID)), hubTestTimeout))
	release()

	gotID, outcome := matchDeletedOutcome(t, nextFrameOf(t, tap, "match.deleted"))
	if gotID != f.matchID || outcome != "deleted" {
		t.Fatalf("match.deleted for %d (%s), want %d deleted, after its clip", gotID, outcome, f.matchID)
	}
	if !f.clipIsGone(clipID) || !matchIsGone(t, f.fixture, f.matchID) {
		t.Fatal("the clip or the recording is still there")
	}
}

func TestASecondDeleteOfAPendingRowRunsNothing(t *testing.T) {
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	id := f.insertMatch(store.NewMatch{})
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), hubTestTimeout))
	f.server.deletes.lockWait = time.Minute
	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), time.Second))

	if got := f.server.deletes.Pending().MatchIDs; !slices.Equal(got, []int64{id}) {
		t.Fatalf("pending = %v, want match %d once", got, id)
	}
	release()
	nextFrameOf(t, tap, "match.deleted")
	noFrameOf(t, tap, "match.deleted")
}

// SQLite gives a new row the highest id in use plus one, so a row a storage pass drops while its delete
// waits can hand its id to the next one stored. The queued delete must leave that newer row alone.

func TestAQueuedClipDeleteLeavesANewerClipThatTookItsID(t *testing.T) {
	f := newClipFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	id := f.clipAt(f.storedFile("clip-old.mp4", 3), "")
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/clips/%d", id)), hubTestTimeout))
	// The pass holding the lock drops the clip, and a clip cut meanwhile takes its id.
	if err := f.db.DeleteClip(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	newer := f.storedFile("clip-new.mp4", 3)
	newerID := f.insertClip(store.NewClip{ParentMatchID: f.matchID, EndOffsetS: 5, VideoPath: newer, CreatedAt: 2_000})
	if newerID != id {
		t.Fatalf("the newer clip is %d, not %d, so the test proves nothing", newerID, id)
	}
	release()

	nextFrameOf(t, tap, "clip.deleted")
	waitUntilIdle(t, f.server.deletes)
	if f.clipIsGone(newerID) || !fileExists(newer) {
		t.Fatal("the queued delete removed the newer clip that took its id")
	}
}

func TestAQueuedMatchDeleteLeavesANewerRecordingThatTookItsID(t *testing.T) {
	f := newFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	id := f.insertMatch(store.NewMatch{VideoPath: f.storedFile("old.mp4", 3)})
	tap := tapEvents(t, f.hub)
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/matches/%d", id)), hubTestTimeout))
	// The holder of the lock releases the row, and the next match finalized takes its id.
	if _, err := f.db.DeleteMatch(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	newer := f.storedFile("new.mp4", 3)
	newerID := f.insertMatch(store.NewMatch{VideoPath: newer, CreatedAt: 2_000})
	if newerID != id {
		t.Fatalf("the newer recording is %d, not %d, so the test proves nothing", newerID, id)
	}
	release()

	gotID, outcome := matchDeletedOutcome(t, nextFrameOf(t, tap, "match.deleted"))
	if gotID != id || outcome != "deleted" {
		t.Fatalf("match.deleted for %d (%s), want %d deleted", gotID, outcome, id)
	}
	waitUntilIdle(t, f.server.deletes)
	if matchIsGone(t, f, newerID) || !fileExists(newer) {
		t.Fatal("the queued delete removed the newer recording that took its id")
	}
}

func TestADeleteOfTheNewerRowThatTookAnIDIsItsOwn(t *testing.T) {
	f := newClipFixture(t)
	f.server.deletes.lockWait = 50 * time.Millisecond
	id := f.clipAt("", "")
	release := holdLock(t, f.lock)

	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/clips/%d", id)), hubTestTimeout))
	if err := f.db.DeleteClip(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	newer := f.storedFile("clip-new.mp4", 3)
	if newerID := f.insertClip(store.NewClip{ParentMatchID: f.matchID, EndOffsetS: 5, VideoPath: newer, CreatedAt: 2_000}); newerID != id {
		t.Fatalf("the newer clip is %d, not %d, so the test proves nothing", newerID, id)
	}
	// Not the pending delete asked for again: it would run nothing and leave the newer clip.
	wantQueued(t, answeredWithin(t, f.sendAsync(http.MethodDelete, fmt.Sprintf("/clips/%d", id)), time.Second))
	if got := f.server.deletes.Pending().ClipIDs; !slices.Equal(got, []int64{id}) {
		t.Fatalf("pending = %v, want clip %d once", got, id)
	}
	release()

	waitUntilIdle(t, f.server.deletes)
	if !f.clipIsGone(id) || fileExists(newer) {
		t.Fatal("the delete of the newer clip didn't remove it and its file")
	}
}

func TestADeleteWhoseWindowWentIsStillDone(t *testing.T) {
	// Closing the window destroys WebView2 and every request it had open. The delete is the core's by
	// then, so it carries on.
	f := newFixture(t)
	f.server.deletes.lockWait = time.Minute
	id := f.insertMatch(store.NewMatch{})
	release := holdLock(t, f.lock)

	// Gone while the request waits on the lock, after the delete has reached the core.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	defer cancel()
	req := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/matches/%d", id), nil).WithContext(ctx)
	req.Header.Set(TokenHeader, testToken)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		f.server.ServeHTTP(rec, req)
		answered <- rec
	}()
	answeredWithin(t, answered, hubTestTimeout)

	release()
	waitUntilIdle(t, f.server.deletes)
	if !matchIsGone(t, f, id) {
		t.Fatal("the delete was dropped with the request")
	}
}

// queueFixture is a DeleteQueue on its own, for what the routes can't easily make happen.
func queueFixture(t *testing.T) (*DeleteQueue, *sync.Mutex, *session) {
	t.Helper()
	hub := NewHub(quietLog())
	hub.SetStatus(func() StatusSnapshot { return StatusSnapshot{} })
	t.Cleanup(hub.Close)
	lock := &sync.Mutex{}
	q := NewDeleteQueue(lock, hub, quietLog())
	q.lockWait = 20 * time.Millisecond
	return q, lock, tapEvents(t, hub)
}

func failingDelete(err error) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return "", err }
}

func TestAQueuedDeleteThatFailsSaysWhy(t *testing.T) {
	// No request is left to carry the reason, so a frame does.
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"a refusal meant for the user", badRequest("the file is in use"), "the file is in use"},
		// Like a request's 500, a raw error is for the log.
		{"anything else", errors.New("disk I/O error"), "internal error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q, lock, tap := queueFixture(t)
			release := holdLock(t, lock)

			_, queued, err := q.do(context.Background(), deleteKey{deleteKindMatch, 7, 0}, failingDelete(tc.err),
				func(string) { t.Error("a failed delete was announced as done") })
			if err != nil || !queued {
				t.Fatalf("queued = %v, err = %v, want it queued", queued, err)
			}
			release()

			var got deleteFailure
			if err := json.Unmarshal(nextFrameOf(t, tap, "delete.failed").Payload, &got); err != nil {
				t.Fatal(err)
			}
			if want := (deleteFailure{Kind: "match", ID: 7, Message: tc.want}); got != want {
				t.Fatalf("delete.failed = %+v, want %+v", got, want)
			}
		})
	}
}

func TestADeleteThatFailsWithinTheWaitIsTheRequestsToReport(t *testing.T) {
	q, _, tap := queueFixture(t)
	q.lockWait = time.Minute
	refused := badRequest("the file is in use")

	_, queued, err := q.do(context.Background(), deleteKey{deleteKindClip, 3, 0}, failingDelete(refused), func(string) {})

	if queued || !errors.Is(err, refused) {
		t.Fatalf("queued = %v, err = %v, want the refusal", queued, err)
	}
	noFrameOf(t, tap, "delete.failed")
}

func TestThePendingListKeepsTheOrderDeletesCameIn(t *testing.T) {
	q, lock, _ := queueFixture(t)
	release := holdLock(t, lock)
	done := func(context.Context) (string, error) { return "deleted", nil }

	for _, key := range []deleteKey{{deleteKindMatch, 9, 0}, {deleteKindClip, 4, 0}, {deleteKindMatch, 2, 0}, {deleteKindClip, 9, 0}} {
		if _, queued, err := q.do(context.Background(), key, done, func(string) {}); err != nil || !queued {
			t.Fatalf("%v: queued = %v, err = %v", key, queued, err)
		}
	}

	got := q.Pending()
	if !slices.Equal(got.MatchIDs, []int64{9, 2}) || !slices.Equal(got.ClipIDs, []int64{4, 9}) {
		t.Fatalf("pending = %+v", got)
	}
	release()
	waitUntilIdle(t, q)
	if got := q.Pending(); len(got.MatchIDs) != 0 || len(got.ClipIDs) != 0 {
		t.Fatalf("pending = %+v once every delete ran", got)
	}
}

func TestQuittingRunsTheDeletesStillPending(t *testing.T) {
	q, lock, _ := queueFixture(t)
	release := holdLock(t, lock)
	var ran atomic.Bool
	_, queued, _ := q.do(context.Background(), deleteKey{deleteKindMatch, 7, 0},
		func(context.Context) (string, error) { ran.Store(true); return "deleted", nil }, func(string) {})
	if !queued {
		t.Fatal("the delete wasn't queued")
	}

	closed := make(chan struct{})
	go func() {
		q.Close()
		close(closed)
	}()
	// The quit stops the storage passes, which lets go of the lock.
	time.Sleep(20 * time.Millisecond)
	release()

	select {
	case <-closed:
	case <-time.After(hubTestTimeout):
		t.Fatal("Close didn't return once the deletes were done")
	}
	if !ran.Load() {
		t.Fatal("the app quit without doing a delete it had accepted")
	}
	if _, _, err := q.do(context.Background(), deleteKey{deleteKindMatch, 8, 0}, failingDelete(nil), func(string) {}); !errors.Is(err, errDeletesClosed) {
		t.Fatalf("a delete after Close: err = %v, want it refused", err)
	}
}

func TestQuittingGivesUpOnADeleteTheLockStillHolds(t *testing.T) {
	// A pass that hangs past the quit must not hold the app open, nor let the delete run against a
	// database that has closed by then.
	q, lock, _ := queueFixture(t)
	q.drainLimit = 50 * time.Millisecond
	release := holdLock(t, lock)
	var ran atomic.Bool
	_, queued, _ := q.do(context.Background(), deleteKey{deleteKindClip, 7, 0},
		func(context.Context) (string, error) { ran.Store(true); return "deleted", nil }, func(string) {})
	if !queued {
		t.Fatal("the delete wasn't queued")
	}

	closed := make(chan struct{})
	go func() {
		q.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(hubTestTimeout):
		t.Fatal("Close kept waiting for the lock")
	}
	release()
	waitUntilIdle(t, q)
	if ran.Load() {
		t.Fatal("a delete ran after Close had given up on it")
	}
}

func TestAQueuedDeleteThatFailsWithNoWindowOpenIsToldToTheNextOne(t *testing.T) {
	hub := NewHub(quietLog())
	hub.SetStatus(func() StatusSnapshot { return StatusSnapshot{} })
	t.Cleanup(hub.Close)
	lock := &sync.Mutex{}
	q := NewDeleteQueue(lock, hub, quietLog())
	q.lockWait = 20 * time.Millisecond
	release := holdLock(t, lock)

	if _, queued, _ := q.do(context.Background(), deleteKey{deleteKindClip, 4, 0}, failingDelete(badRequest("the file is in use")), func(string) {}); !queued {
		t.Fatal("the delete wasn't queued")
	}
	release()
	waitUntilIdle(t, q)

	// The window, closed to the tray meanwhile, is opened again.
	tap := tapEvents(t, hub)
	var got deleteFailure
	if err := json.Unmarshal(nextFrameOf(t, tap, "delete.failed").Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "clip" || got.ID != 4 || got.Message != "the file is in use" {
		t.Fatalf("delete.failed = %+v", got)
	}
}

// heldRun is a delete that, once running, waits until the test lets it finish: a database write that
// takes a while after the files have gone. Cleanup lets it go, so a failing test leaves no worker
// stuck.
type heldRun struct {
	started  chan struct{}
	proceed  chan struct{}
	finished atomic.Bool
	once     sync.Once
}

func newHeldRun(t *testing.T) *heldRun {
	t.Helper()
	h := &heldRun{started: make(chan struct{}), proceed: make(chan struct{})}
	t.Cleanup(h.finish)
	return h
}

func (h *heldRun) run(context.Context) (string, error) {
	close(h.started)
	<-h.proceed
	h.finished.Store(true)
	return "deleted", nil
}

func (h *heldRun) finish() { h.once.Do(func() { close(h.proceed) }) }

func (h *heldRun) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-h.started:
	case <-time.After(hubTestTimeout):
		t.Fatal("the delete never started")
	}
}

func TestQuittingWaitsForTheDeleteThatIsRunning(t *testing.T) {
	// Its files may be gone already: closing the database before its row goes would leave the row
	// pointing at them.
	q, _, _ := queueFixture(t)
	q.drainLimit = 50 * time.Millisecond
	running := newHeldRun(t)
	var nextRan atomic.Bool
	if _, queued, _ := q.do(context.Background(), deleteKey{deleteKindMatch, 7, 0}, running.run, func(string) {}); !queued {
		t.Fatal("the running delete wasn't answered queued")
	}
	if _, queued, _ := q.do(context.Background(), deleteKey{deleteKindMatch, 8, 0},
		func(context.Context) (string, error) { nextRan.Store(true); return "deleted", nil }, func(string) {}); !queued {
		t.Fatal("the delete behind it wasn't queued")
	}
	running.waitStarted(t)

	closed := make(chan struct{})
	go func() {
		q.Close()
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("Close returned while a delete was still running, and the database closes next")
	case <-time.After(300 * time.Millisecond):
	}
	running.finish()

	select {
	case <-closed:
	case <-time.After(hubTestTimeout):
		t.Fatal("Close didn't return once the running delete was done")
	}
	if !running.finished.Load() {
		t.Fatal("Close returned before the running delete was done")
	}
	waitUntilIdle(t, q)
	if nextRan.Load() {
		t.Fatal("a delete started after Close had given up on the rest")
	}
}

// logCapture collects what a logger writes, for a test that checks what the quit said.
type logCapture struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func TestQuittingSaysSoWhenARunningDeleteDoesNotFinishInTime(t *testing.T) {
	q, _, _ := queueFixture(t)
	logs := &logCapture{}
	q.log = slog.New(slog.NewTextHandler(logs, nil))
	q.drainLimit = 50 * time.Millisecond
	q.runSettle = 100 * time.Millisecond
	running := newHeldRun(t)
	q.do(context.Background(), deleteKey{deleteKindClip, 7, 0}, running.run, func(string) {})
	running.waitStarted(t)

	closed := make(chan struct{})
	go func() {
		q.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(hubTestTimeout):
		t.Fatal("Close kept waiting for a delete that hung")
	}

	got := logs.String()
	if !strings.Contains(got, "still running") || !strings.Contains(got, "clip 7") {
		t.Fatalf("the quit didn't say a delete was left running; log:\n%s", got)
	}
}
