package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const hubTestTimeout = 5 * time.Second

// hubFrame is one decoded frame, with the payload left raw.
type hubFrame struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// hubClient is a real WebSocket connection to a fixture's /ws.
type hubClient struct {
	t    *testing.T
	conn *websocket.Conn
}

func hubServer(t *testing.T, f *fixture) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(f.server)
	t.Cleanup(server.Close)
	return server
}

func hubURL(server *httptest.Server, query string) string {
	return "ws" + strings.TrimPrefix(server.URL, "http") + "/ws" + query
}

func hubDial(t *testing.T, server *httptest.Server) *hubClient {
	t.Helper()
	return hubDialQuery(t, server, "?token="+testToken)
}

// hubDialLibrary connects as the library's socket does, asking for the delete failures.
func hubDialLibrary(t *testing.T, server *httptest.Server) *hubClient {
	t.Helper()
	return hubDialQuery(t, server, "?token="+testToken+"&deleteFailures=1")
}

func hubDialQuery(t *testing.T, server *httptest.Server, query string) *hubClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hubTestTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, hubURL(server, query), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return &hubClient{t: t, conn: conn}
}

func (c *hubClient) read() (hubFrame, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hubTestTimeout)
	defer cancel()
	_, data, err := c.conn.Read(ctx)
	if err != nil {
		return hubFrame{}, err
	}
	var frame hubFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		c.t.Fatalf("frame is not an envelope: %v (%q)", err, data)
	}
	return frame, nil
}

func (c *hubClient) mustRead() hubFrame {
	c.t.Helper()
	frame, err := c.read()
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	return frame
}

// hubWaitForSessions waits until the Hub has registered n clients. A client's first frame is queued
// before it is registered, so reading that frame doesn't prove a broadcast would reach it yet.
func hubWaitForSessions(t *testing.T, hub *Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(hubTestTimeout)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		count := len(hub.sessions)
		hub.mu.Unlock()
		if count == n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("the hub never reached %d sessions", n)
}

func TestANewConnectionGetsTheStatusFirstAndThenTheBroadcasts(t *testing.T) {
	f := newFixture(t)
	f.status.Store(&StatusSnapshot{FSM: FSMStatus{State: "RECORDING"}, OBS: OBSStatus{Recording: true}})
	client := hubDial(t, hubServer(t, f))

	first := client.mustRead()
	if first.Type != "status" {
		t.Fatalf("first frame = %q, want the status", first.Type)
	}
	var snapshot StatusSnapshot
	if err := json.Unmarshal(first.Payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.FSM.State != "RECORDING" || !snapshot.OBS.Recording {
		t.Fatalf("first frame carried %+v, not the current status", snapshot)
	}

	hubWaitForSessions(t, f.hub, 1)
	f.hub.Publish("match.recorded", map[string]any{"id": 7})
	second := client.mustRead()
	if second.Type != "match.recorded" || string(second.Payload) != `{"id":7}` {
		t.Fatalf("second frame = %s %s", second.Type, second.Payload)
	}
}

// A heartbeat that overtook the first frame would leave a new window showing stale state until the
// next tick. The snapshot is held open here while a broadcaster spins, which is the widest that race
// can be made.
func TestABroadcastNeverOvertakesTheFirstStatusFrame(t *testing.T) {
	f := newFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	f.hub.SetStatus(func() StatusSnapshot {
		if once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
		return StatusSnapshot{}
	})
	server := hubServer(t, f)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-entered
		close(release)
		for {
			select {
			case <-stop:
				return
			default:
				f.hub.Publish("heartbeat", nil)
				// Paced, or the flood itself would get the client dropped as one that stopped reading.
				time.Sleep(time.Millisecond)
			}
		}
	}()

	client := hubDial(t, server)
	first := client.mustRead()
	if first.Type != "status" {
		t.Fatalf("first frame = %q: a broadcast overtook the first status frame", first.Type)
	}
	// The broadcaster keeps going until one of its frames arrives, which proves the session was
	// registered and not just primed.
	for {
		frame := client.mustRead()
		if frame.Type == "heartbeat" {
			break
		}
	}
	close(stop)
	<-done
}

func TestANilPayloadIsSentAsNull(t *testing.T) {
	f := newFixture(t)
	client := hubDial(t, hubServer(t, f))
	client.mustRead()
	hubWaitForSessions(t, f.hub, 1)

	f.hub.Publish("retention.swept", nil)
	frame := client.mustRead()
	if frame.Type != "retention.swept" || string(frame.Payload) != "null" {
		t.Fatalf("frame = %s %s", frame.Type, frame.Payload)
	}
}

func TestPublishingCostsNothingWhileNoWindowIsOpen(t *testing.T) {
	hub := NewHub(quietLog())
	var snapshots atomic.Int32
	hub.SetStatus(func() StatusSnapshot {
		snapshots.Add(1)
		return StatusSnapshot{}
	})

	hub.PublishStatus()
	hub.Publish("match.recorded", map[string]any{"id": 1})

	if got := snapshots.Load(); got != 0 {
		t.Fatalf("the status was read %d times with nobody to send it to", got)
	}
}

// A queued delete that fails while the window is closed to the tray would otherwise leave its row back
// in the list with nothing to say why.
func TestAFrameNoWindowGotGoesToTheNextOneThatConnects(t *testing.T) {
	f := newFixture(t)
	f.hub.PublishOrKeep("delete.failed", map[string]any{"kind": "match", "id": 7, "message": "nope"})

	client := hubDialLibrary(t, hubServer(t, f))
	if first := client.mustRead(); first.Type != "status" {
		t.Fatalf("first frame = %q, want the status", first.Type)
	}
	kept := client.mustRead()
	if kept.Type != "delete.failed" || string(kept.Payload) != `{"id":7,"kind":"match","message":"nope"}` {
		t.Fatalf("second frame = %s %s, want the kept failure", kept.Type, kept.Payload)
	}

	// Only once: a window opened after it doesn't hear of it again.
	later := hubDialLibrary(t, hubServer(t, f))
	later.mustRead()
	hubWaitForSessions(t, f.hub, 2)
	f.hub.Publish("match.recorded", map[string]any{"id": 8})
	if next := later.mustRead(); next.Type != "match.recorded" {
		t.Fatalf("frame after the status = %q, want the broadcast", next.Type)
	}
}

func TestAFrameAWindowGotIsNotKept(t *testing.T) {
	hub := NewHub(quietLog())
	open := newSession()
	open.takesKept = true
	hub.add(open)

	hub.PublishOrKeep("delete.failed", map[string]any{"id": 7})
	<-open.frames
	hub.remove(open)

	next := newSession()
	next.takesKept = true
	hub.add(next)
	select {
	case frame := <-next.frames:
		t.Fatalf("the next window got %s, which the open one already had", frame)
	default:
	}
}

func TestOnlyTheNewestKeptFramesAreKept(t *testing.T) {
	hub := NewHub(quietLog())
	for i := range maxKeptFrames + 5 {
		hub.PublishOrKeep("delete.failed", map[string]any{"id": i})
	}

	next := newSession()
	next.takesKept = true
	hub.add(next)
	if got := len(next.frames); got != maxKeptFrames {
		t.Fatalf("%d frames kept, want %d", got, maxKeptFrames)
	}
	if first := <-next.frames; string(first) != `{"type":"delete.failed","payload":{"id":5}}` {
		t.Fatalf("oldest kept frame = %s, want the sixth one", first)
	}
}

// The window opens two sockets and only the library's shows a delete failure, so one handed to the
// player's would be lost.
func TestAFrameOnlyTheLibrarysSocketShowsIsKeptForItNotSentToThePlayers(t *testing.T) {
	f := newFixture(t)
	server := hubServer(t, f)
	player := hubDial(t, server)
	player.mustRead()
	hubWaitForSessions(t, f.hub, 1)

	f.hub.PublishOrKeep("delete.failed", map[string]any{"kind": "clip", "id": 3, "message": "nope"})
	f.hub.Publish("match.recorded", map[string]any{"id": 8})
	if next := player.mustRead(); next.Type != "match.recorded" {
		t.Fatalf("the player's socket got %q, want only the broadcast", next.Type)
	}

	library := hubDialLibrary(t, server)
	library.mustRead()
	if kept := library.mustRead(); kept.Type != "delete.failed" || string(kept.Payload) != `{"id":3,"kind":"clip","message":"nope"}` {
		t.Fatalf("second frame = %s %s, want the kept failure", kept.Type, kept.Payload)
	}
}

func TestAFrameTheLibrarysSocketGotIsNotSentToThePlayers(t *testing.T) {
	hub := NewHub(quietLog())
	player, library := newSession(), newSession()
	library.takesKept = true
	hub.add(player)
	hub.add(library)

	hub.PublishOrKeep("delete.failed", map[string]any{"id": 7})
	if got := len(library.frames); got != 1 {
		t.Fatalf("the library's socket got %d frames, want the failure", got)
	}
	if got := len(player.frames); got != 0 {
		t.Fatalf("the player's socket got %d frames, want none", got)
	}

	// Nor kept: the library's socket had it.
	next := newSession()
	next.takesKept = true
	hub.add(next)
	if got := len(next.frames); got != 0 {
		t.Fatalf("the next socket got %d frames, which the library's one already had", got)
	}
}

func TestOnlyTheExactParameterAsksForKeptFrames(t *testing.T) {
	for query, want := range map[string]bool{
		"token=x&deleteFailures=1": true,
		"deleteFailures=1":         true,
		"token=x":                  false,
		"":                         false,
		"deleteFailures=0":         false,
		"deleteFailures=10":        false,
		"xdeleteFailures=1":        false,
	} {
		if got := takesKept(query); got != want {
			t.Errorf("takesKept(%q) = %v, want %v", query, got, want)
		}
	}
}

// Publish runs inside the state machine, so a window that has stopped reading must cost it nothing.
func TestAClientThatStopsReadingIsDroppedWithoutBlockingThePublisher(t *testing.T) {
	hub := NewHub(quietLog())
	stuck, healthy := newSession(), newSession()
	hub.add(stuck)
	hub.add(healthy)

	published := make(chan struct{})
	go func() {
		defer close(published)
		for range sessionBuffer + 1 {
			hub.Publish("heartbeat", nil)
			// The healthy client keeps up; the stuck one never reads.
			<-healthy.frames
		}
	}()
	select {
	case <-published:
	case <-time.After(hubTestTimeout):
		t.Fatal("Publish blocked on a client that had stopped reading")
	}

	select {
	case <-stuck.gone:
	default:
		t.Fatal("the stuck client was not dropped")
	}
	select {
	case <-healthy.gone:
		t.Fatal("the client that kept up was dropped")
	default:
	}
	hubWaitForSessions(t, hub, 1)
}

// net/http's Shutdown doesn't wait for a hijacked connection, so only the Hub can end one.
func TestCloseDisconnectsEveryClientAndRefusesNewOnes(t *testing.T) {
	f := newFixture(t)
	server := hubServer(t, f)
	client := hubDial(t, server)
	client.mustRead()
	hubWaitForSessions(t, f.hub, 1)

	f.hub.Close()

	if _, err := client.read(); err == nil {
		t.Fatal("a client was still connected after Close")
	}
	late := hubDial(t, server)
	if _, err := late.read(); err == nil {
		t.Fatal("a client connected after Close was served")
	}
	hubWaitForSessions(t, f.hub, 0)
}

func TestAClientLeavingIsForgotten(t *testing.T) {
	f := newFixture(t)
	client := hubDial(t, hubServer(t, f))
	client.mustRead()
	hubWaitForSessions(t, f.hub, 1)

	client.conn.Close(websocket.StatusNormalClosure, "")

	hubWaitForSessions(t, f.hub, 0)
}

func TestTheSocketIsBehindTheTokenAndTheOriginList(t *testing.T) {
	f := newFixture(t)
	server := hubServer(t, f)
	cases := []struct {
		name   string
		query  string
		origin string
		want   int
	}{
		{"no token", "", "", http.StatusUnauthorized},
		{"wrong token", "?token=nope", "", http.StatusUnauthorized},
		{"disallowed origin with the token", "?token=" + testToken, "https://evil.example", http.StatusForbidden},
		{"the window's origin with the token", "?token=" + testToken, testOrigin, http.StatusSwitchingProtocols},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), hubTestTimeout)
			defer cancel()
			options := &websocket.DialOptions{HTTPHeader: http.Header{}}
			if tc.origin != "" {
				options.HTTPHeader.Set("Origin", tc.origin)
			}
			conn, response, err := websocket.Dial(ctx, hubURL(server, tc.query), options)
			if conn != nil {
				defer conn.CloseNow()
			}
			if response == nil {
				t.Fatalf("no response: %v", err)
			}
			if response.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", response.StatusCode, tc.want)
			}
		})
	}
}
