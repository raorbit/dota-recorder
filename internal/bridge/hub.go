package bridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	// sessionBuffer is how many frames a client can fall behind by before it's dropped. A status frame
	// goes out every five seconds, so only a client that has stopped reading ever gets this far.
	sessionBuffer = 64

	writeTimeout = 5 * time.Second

	// maxKeptFrames bounds what PublishOrKeep holds for the next client, the oldest dropped first.
	maxKeptFrames = 20

	// takesKeptParam is what a client adds to its query when it connects (/ws?deleteFailures=1) to say
	// it shows the frames PublishOrKeep sends: the library's socket does, the player's own one doesn't.
	// Only such a client is sent those frames, and only it is handed the ones kept.
	takesKeptParam = "deleteFailures=1"
)

// envelope is the shape of every frame.
type envelope struct {
	Type    string `json:"type"`
	Payload any    `json:"payload"`
}

// Hub pushes status and library events to the open windows. Publish is called from inside the state
// machine, so it never waits on a client: each one has its own buffered queue and writer, and a client
// that falls too far behind is dropped. The renderer reconnects by itself and reloads what it missed.
type Hub struct {
	log      *slog.Logger
	snapshot func() StatusSnapshot

	mu       sync.Mutex
	sessions map[*session]struct{}
	closed   bool
	// kept holds what PublishOrKeep sent while no client that takes it was connected, oldest first,
	// for the next one.
	kept [][]byte
}

type session struct {
	frames chan []byte
	// takesKept is set for a client that connected with takesKeptParam. Set before the session is
	// added and never changed, so the Hub reads it without a lock of its own.
	takesKept bool
	// gone closes when the session has been dropped.
	gone     chan struct{}
	dropOnce sync.Once
}

func newSession() *session {
	return &session{frames: make(chan []byte, sessionBuffer), gone: make(chan struct{})}
}

func (s *session) drop() {
	s.dropOnce.Do(func() { close(s.gone) })
}

// NewHub returns a Hub with no status source. Call SetStatus before anything can connect.
func NewHub(logger *slog.Logger) *Hub {
	return &Hub{
		log:      logger,
		snapshot: func() StatusSnapshot { return StatusSnapshot{} },
		sessions: make(map[*session]struct{}),
	}
}

// SetStatus names where status comes from. It exists because the state machine needs the Hub to
// publish through and the status needs the state machine.
func (h *Hub) SetStatus(snapshot func() StatusSnapshot) {
	h.snapshot = snapshot
}

// Publish sends one event to every client. A nil payload is sent as null.
func (h *Hub) Publish(kind string, payload any) {
	if !h.hasSessions() {
		return
	}
	h.broadcast(kind, payload)
}

// PublishStatus sends a fresh status frame to every client. It costs nothing while no window is open.
func (h *Hub) PublishStatus() {
	if !h.hasSessions() {
		return
	}
	h.broadcast("status", h.snapshot())
}

func (h *Hub) hasSessions() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions) > 0
}

// PublishOrKeep sends a one-off event a window must see even if none is open now, to the clients that
// take it (takesKeptParam): with none of them connected it is kept, and the next one to connect gets
// it right after its first status frame. It's for news nothing else carries, such as a queued delete
// that failed while the window was closed to the tray: the row would be back in the list with nothing
// to say why. The player's socket shows no such frame, so it is never sent one: handed to it, the
// frame would be lost.
func (h *Hub) PublishOrKeep(kind string, payload any) {
	frame, err := encodeFrame(kind, payload)
	if err != nil {
		h.log.Warn("bridge: could not encode an event", "type", kind, "err", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if h.sendLocked(frame, true) > 0 {
		return
	}
	h.kept = append(h.kept, frame)
	if over := len(h.kept) - maxKeptFrames; over > 0 {
		h.kept = h.kept[over:]
	}
}

func (h *Hub) broadcast(kind string, payload any) {
	frame, err := encodeFrame(kind, payload)
	if err != nil {
		h.log.Warn("bridge: could not encode an event", "type", kind, "err", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sendLocked(frame, false)
}

// sendLocked queues a frame for every client, or with onlyTakers for those that take kept frames, and
// says how many it was queued for. Call it with mu held.
func (h *Hub) sendLocked(frame []byte, onlyTakers bool) int {
	sent := 0
	for s := range h.sessions {
		if onlyTakers && !s.takesKept {
			continue
		}
		select {
		case s.frames <- frame:
			sent++
		default:
			h.log.Debug("bridge: dropping a client that stopped reading")
			delete(h.sessions, s)
			s.drop()
		}
	}
	return sent
}

// takesKept reports whether a connection's raw query carries takesKeptParam.
func takesKept(rawQuery string) bool {
	for _, param := range strings.Split(rawQuery, "&") {
		if param == takesKeptParam {
			return true
		}
	}
	return false
}

func encodeFrame(kind string, payload any) ([]byte, error) {
	return json.Marshal(envelope{Type: kind, Payload: payload})
}

// add registers a session, and refuses once the Hub has closed. A session that takes kept frames gets
// what PublishOrKeep kept for it, under the same lock as registering it, so a kept frame comes after
// the status frame already queued and before any broadcast, and none is both kept and sent, or
// neither. One that doesn't take them leaves them for one that does.
func (h *Hub) add(s *session) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	h.sessions[s] = struct{}{}
	if !s.takesKept {
		return true
	}
	for _, frame := range h.kept {
		select {
		case s.frames <- frame:
		default:
			// Can't happen: the buffer holds more than the status frame and every kept one.
		}
	}
	h.kept = nil
	return true
}

func (h *Hub) remove(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions, s)
}

// Close disconnects every client. net/http's Shutdown doesn't wait for hijacked connections, so
// nothing else ends them.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.sessions {
		delete(h.sessions, s)
		s.drop()
	}
}

// serve handles one WebSocket connection until it ends.
func (h *Hub) serve(w http.ResponseWriter, r *http.Request) {
	// Server.ServeHTTP has already held the Origin against the allow-list, and the Wails origin is
	// never the bridge's own host, which is all the library's check would accept.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		h.log.Debug("bridge: websocket handshake failed", "err", err)
		return
	}
	defer conn.CloseNow()

	// Queued before the session is visible to a broadcast, so nothing can overtake it and leave the
	// client showing a stale card until the next tick.
	s := newSession()
	s.takesKept = takesKept(r.URL.RawQuery)
	frame, err := encodeFrame("status", h.snapshot())
	if err != nil {
		h.log.Warn("bridge: could not encode the first status frame", "err", err)
	} else {
		s.frames <- frame
	}
	if !h.add(s) {
		return
	}
	defer h.remove(s)

	// The renderer never sends anything, so a read only ever ends in the connection closing.
	ctx := conn.CloseRead(context.Background())
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.gone:
			return
		case frame := <-s.frames:
			writeCtx, cancel := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(writeCtx, websocket.MessageText, frame)
			cancel()
			if err != nil {
				h.log.Debug("bridge: dropping a client after a failed write", "err", err)
				return
			}
		}
	}
}
