package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// DeleteQueue runs the window's recording and clip deletes (DELETE /matches/{id} and DELETE
// /clips/{id}) under the maintenance lock without keeping a request waiting for as long as a storage
// pass holds it.
//
// A delete has to hold that lock (deleteMatch says why), and the archiver holds it through a whole
// pass of copies to a slower drive, as do boot's folder reconcile on an offline drive and a clip
// re-encode: minutes, or as long as a hung copy hangs. A request that waited all that time kept one of
// the six connections WebView2 opens to the bridge, so six such deletes left the library reload,
// thumbnails, /status and the player's range requests queued behind them until they timed out. So
// every delete goes to this queue's one worker, which runs them one at a time in the order they came,
// each once it has the lock. The request waits at most lockWait for its own delete and answers with
// what it did; past that it answers 202 "queued", and the worker finishes the delete on its own. A
// delete that arrives while another is pending would only wait behind it, so it is answered "queued"
// at once: at most one request waits at a time.
//
// The order matters: a recording deleted after its clips must find them gone, or it is left a stub.
//
// Every delete accepted and not finished is pending here, keyed by the row it deletes: its kind (a
// recording and a clip with the same number are two deletes), its id, and when it was created. The
// schema has no AUTOINCREMENT, so SQLite gives a new row the highest id in use plus one, and a row a
// storage pass removes while its delete waits can hand its id to the next one: a delete of that newer
// row is a delete of its own, not this one again. The status lists the ids, so the window marks those
// rows as being deleted, a window opened after the delete was asked for included. A second delete of a
// pending one runs nothing and is answered "queued". A finished delete's frame (match.deleted,
// clip.deleted) goes out wherever it ran. A queued one that fails says so in a delete.failed frame,
// since no request is left to carry the reason, and with no window open the next one to connect gets
// it.
//
// The queue lives in the core, not in the window, so closing the window (which destroys WebView2 and
// every request it had open) drops nothing. At quit, Close gives what is still pending a bounded time
// to run once the storage passes have stopped, and logs whatever it couldn't.
type DeleteQueue struct {
	lock sync.Locker
	hub  *Hub
	log  *slog.Logger
	// lockWait bounds how long a request waits for its own delete; drainLimit how long Close waits for
	// the pending ones, and runSettle how much longer for one already running once that is over. Fields
	// rather than constants so a test needn't wait that long.
	lockWait   time.Duration
	drainLimit time.Duration
	runSettle  time.Duration

	mu sync.Mutex
	// pending holds every delete accepted and not finished, oldest first. The worker is always on the
	// first one.
	pending []*pendingDelete
	byKey   map[deleteKey]*pendingDelete
	working bool
	// idle closes when the worker stops with nothing left to do.
	idle chan struct{}
	// closed refuses new deletes; dropped tells the worker to run none of those left.
	closed  bool
	dropped bool
	// running is the delete whose run is under way, nil between runs, and ran closes when that run
	// returns. Set together with the dropped check, so once dropped is set no other run starts and
	// Close knows which one it has to wait for.
	running *pendingDelete
	ran     chan struct{}
}

const (
	// deleteLockWait is how long a delete request waits for its delete before it is answered "queued".
	deleteLockWait = 30 * time.Second
	// deleteDrainLimit is how long the quit waits for the deletes still pending.
	deleteDrainLimit = 10 * time.Second
	// deleteRunSettle is how much longer the quit waits, past the drain limit, for a delete that is
	// already running: it may have unlinked its files and not yet dropped its row, and the database
	// closes once Close returns.
	deleteRunSettle = 2 * time.Second
)

// errDeletesClosed refuses a delete asked for while the app quits.
var errDeletesClosed = &apiError{status: http.StatusServiceUnavailable, message: "The recorder is shutting down"}

type deleteKind string

const (
	deleteKindMatch deleteKind = "match"
	deleteKindClip  deleteKind = "clip"
)

// deleteKey names the row a delete is for. Its run must check that the row under that id is still the
// one created at createdAt before it touches it, as the id alone may name a newer row by then.
type deleteKey struct {
	kind      deleteKind
	id        int64
	createdAt int64
}

func (k deleteKey) String() string {
	return fmt.Sprintf("%s %d", k.kind, k.id)
}

// pendingDelete is one delete from the request that asked for it until the worker has run it.
type pendingDelete struct {
	key deleteKey
	// run does the delete with the maintenance lock held and says what it did; announce publishes its
	// frame once the lock is released.
	run      func(ctx context.Context) (string, error)
	announce func(outcome string)

	// Guarded by the queue's mu. queued is set once a request has been answered "queued" for this
	// delete: nobody waits on it then, so how it ends is the worker's to report. finished is set when
	// the worker is done with it, so a request whose wait ran out at that moment takes the result
	// rather than answering "queued".
	queued   bool
	finished bool

	// Set before done closes.
	outcome string
	err     error
	done    chan struct{}
}

// PendingDeletes is the status's list of the recordings and clips whose delete the core has accepted
// and not finished, oldest first: queued behind the maintenance lock, or running. Both lists are empty,
// never null, while nothing is pending.
type PendingDeletes struct {
	MatchIDs []int64 `json:"matchIds"`
	ClipIDs  []int64 `json:"clipIds"`
}

// deleteFailure is the delete.failed payload: what a queued delete was deleting, and why it failed.
type deleteFailure struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Message string `json:"message"`
}

// NewDeleteQueue returns a queue whose deletes take lock and whose frames go out through hub.
func NewDeleteQueue(lock sync.Locker, hub *Hub, logger *slog.Logger) *DeleteQueue {
	return &DeleteQueue{
		lock:       lock,
		hub:        hub,
		log:        logger,
		lockWait:   deleteLockWait,
		drainLimit: deleteDrainLimit,
		runSettle:  deleteRunSettle,
		byKey:      make(map[deleteKey]*pendingDelete),
	}
}

// do runs a delete through the queue: run with the lock held, then announce with what it did. It
// returns what the delete did when it ran within the wait, and its error when it failed then. It
// returns queued when the delete was queued instead, or that same delete was pending already: it
// finishes without this call.
func (q *DeleteQueue) do(ctx context.Context, key deleteKey, run func(context.Context) (string, error), announce func(string)) (outcome string, queued bool, err error) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return "", false, errDeletesClosed
	}
	if existing := q.byKey[key]; existing != nil {
		// Whoever asked first may still be waiting, but this caller is told "queued", so a failure
		// has to come as a frame too.
		existing.queued = true
		q.mu.Unlock()
		return "", true, nil
	}
	item := &pendingDelete{key: key, run: run, announce: announce, done: make(chan struct{})}
	// Anything pending holds the lock or waits for it, so this one would only wait behind it: queue it
	// at once rather than keep a second request waiting.
	alone := len(q.pending) == 0
	item.queued = !alone
	q.pending = append(q.pending, item)
	q.byKey[key] = item
	q.startWorkerLocked()
	q.mu.Unlock()

	if !alone {
		q.log.Info("bridge: queued a delete behind another one", "delete", key.String())
		q.hub.PublishStatus()
		return "", true, nil
	}

	timer := time.NewTimer(q.lockWait)
	defer timer.Stop()
	select {
	case <-item.done:
		return item.outcome, false, item.err
	case <-timer.C:
	case <-ctx.Done():
		// The window went, and the request with it. The delete carries on.
	}
	q.mu.Lock()
	if item.finished {
		q.mu.Unlock()
		<-item.done
		return item.outcome, false, item.err
	}
	item.queued = true
	q.mu.Unlock()
	q.log.Info("bridge: queued a delete, the maintenance lock is held", "delete", key.String())
	// So the window marks the row as being deleted until the delete's own frame says it's done.
	q.hub.PublishStatus()
	return "", true, nil
}

func (q *DeleteQueue) startWorkerLocked() {
	if q.working {
		return
	}
	q.working = true
	q.idle = make(chan struct{})
	go q.work(q.idle)
}

// work runs the pending deletes, oldest first, until none is left.
func (q *DeleteQueue) work(idle chan struct{}) {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.working = false
			close(idle)
			q.mu.Unlock()
			return
		}
		next := q.pending[0]
		q.mu.Unlock()

		outcome, err := q.runLocked(next)
		q.finish(next, outcome, err)
	}
}

// runLocked waits for the maintenance lock and runs the delete, unless Close gave up on it meanwhile.
// A panic is taken as a failure, so one bad delete can't take the queue, and the app, down with it.
func (q *DeleteQueue) runLocked(item *pendingDelete) (outcome string, err error) {
	if q.isDropped() {
		return "", errDeletesClosed
	}
	q.lock.Lock()
	defer q.lock.Unlock()
	// Close may have given up while this waited for the lock. Checked under the same mutex that marks
	// the run as under way, so no run starts once Close has dropped the rest.
	q.mu.Lock()
	if q.dropped {
		q.mu.Unlock()
		return "", errDeletesClosed
	}
	ran := make(chan struct{})
	q.running, q.ran = item, ran
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.running, q.ran = nil, nil
		q.mu.Unlock()
		close(ran)
	}()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the delete panicked: %v", r)
		}
	}()
	// Not the request's context: a delete finishes even after the window that asked has gone.
	return item.run(context.Background())
}

func (q *DeleteQueue) isDropped() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dropped
}

// finish takes a delete the worker is done with off the pending list, then publishes how it ended.
func (q *DeleteQueue) finish(item *pendingDelete, outcome string, err error) {
	q.mu.Lock()
	q.pending[0] = nil
	q.pending = q.pending[1:]
	delete(q.byKey, item.key)
	item.finished = true
	queued := item.queued
	q.mu.Unlock()

	// Off the list first, so a status built after its frame never lists the delete as pending.
	switch {
	case err == nil:
		item.announce(outcome)
	case errors.Is(err, errDeletesClosed):
		// Not run because the app is quitting, which Close has logged. No window is left to tell.
	case queued:
		q.log.Warn("bridge: a queued delete failed", "delete", item.key.String(), "err", err)
		q.hub.PublishOrKeep("delete.failed", deleteFailure{Kind: string(item.key.kind), ID: item.key.id, Message: failureText(err)})
	}
	if queued {
		q.hub.PublishStatus()
	}
	item.outcome, item.err = outcome, err
	close(item.done)
}

// failureText is what the window is told about a failed delete. As for a request, only an apiError's
// message is meant for the user; anything else is a bug or a broken disk, which is for the log.
func failureText(err error) string {
	var failure *apiError
	if errors.As(err, &failure) {
		return failure.message
	}
	return "internal error"
}

// Pending lists the deletes accepted and not finished, oldest first, each id once: a row and the newer
// one that took its id can both have a delete pending.
func (q *DeleteQueue) Pending() PendingDeletes {
	pending := PendingDeletes{MatchIDs: []int64{}, ClipIDs: []int64{}}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range q.pending {
		switch item.key.kind {
		case deleteKindMatch:
			if !slices.Contains(pending.MatchIDs, item.key.id) {
				pending.MatchIDs = append(pending.MatchIDs, item.key.id)
			}
		case deleteKindClip:
			if !slices.Contains(pending.ClipIDs, item.key.id) {
				pending.ClipIDs = append(pending.ClipIDs, item.key.id)
			}
		}
	}
	return pending
}

// Close stops taking deletes and gives those still pending until the drain limit to run. Call it once
// the storage passes have stopped, since they hold the lock the deletes wait for, and before the
// database closes. Whatever is still pending then is logged and not run: those rows stay. A delete
// already running by then gets a little longer to finish, because it may have unlinked its files and
// not yet dropped its row: closing the database under it would leave the row pointing at a file that
// is gone. One still running after that is logged as such.
func (q *DeleteQueue) Close() {
	q.mu.Lock()
	q.closed = true
	working, idle := q.working, q.idle
	q.mu.Unlock()
	if !working {
		return
	}

	timer := time.NewTimer(q.drainLimit)
	defer timer.Stop()
	select {
	case <-idle:
		return
	case <-timer.C:
	}
	q.mu.Lock()
	q.dropped = true
	running, ran := q.running, q.ran
	left := make([]string, 0, len(q.pending))
	for _, item := range q.pending {
		if item != running {
			left = append(left, item.key.String())
		}
	}
	q.mu.Unlock()
	if len(left) > 0 {
		q.log.Warn("bridge: quitting with deletes not done, those recordings and clips stay",
			"deletes", strings.Join(left, ", "), "waited", q.drainLimit)
	}
	if running == nil {
		return
	}

	settle := time.NewTimer(q.runSettle)
	defer settle.Stop()
	select {
	case <-ran:
	case <-settle.C:
		q.log.Warn("bridge: quitting while a delete is still running: its files may be gone and its row "+
			"left behind, pointing at them", "delete", running.key.String(), "waited", q.drainLimit+q.runSettle)
	}
}
