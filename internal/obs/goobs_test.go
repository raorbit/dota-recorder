package obs

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeServer speaks enough of obs-websocket v5 for the real goobs client to connect and make requests.
type fakeServer struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	conn     *websocket.Conn
	writes   sync.Mutex
	requests []string
	respond  func(requestType string, data json.RawMessage) (int, any, bool)
	released chan struct{}
	dropped  chan struct{}
}

type serverMessage struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d"`
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, released: make(chan struct{}), dropped: make(chan struct{})}
	upgrader := websocket.Upgrader{Subprotocols: []string{"obswebsocket.json"}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conn = conn
		f.mu.Unlock()
		f.serve(conn)
	}))
	t.Cleanup(func() {
		f.release()
		f.mu.Lock()
		if f.conn != nil {
			f.conn.Close()
		}
		f.mu.Unlock()
		f.server.Close()
	})
	return f
}

func (f *fakeServer) release() {
	select {
	case <-f.released:
	default:
		close(f.released)
	}
}

func (f *fakeServer) address() string {
	return strings.TrimPrefix(f.server.URL, "http://")
}

func (f *fakeServer) send(op int, d any) {
	f.writes.Lock()
	defer f.writes.Unlock()
	f.mu.Lock()
	conn := f.conn
	f.mu.Unlock()
	if conn != nil {
		conn.WriteJSON(map[string]any{"op": op, "d": d})
	}
}

func (f *fakeServer) serve(conn *websocket.Conn) {
	f.send(0, map[string]any{
		"obsWebSocketVersion": "5.7.0",
		"rpcVersion":          1,
		"authentication":      map[string]any{"challenge": "c", "salt": "s"},
	})
	for {
		var message serverMessage
		if err := conn.ReadJSON(&message); err != nil {
			select {
			case <-f.dropped:
			default:
				close(f.dropped)
			}
			return
		}
		switch message.Op {
		case 1: // Identify
			f.send(2, map[string]any{"negotiatedRpcVersion": 1})
		case 6: // Request
			var request struct {
				RequestType string          `json:"requestType"`
				RequestID   string          `json:"requestId"`
				RequestData json.RawMessage `json:"requestData"`
			}
			json.Unmarshal(message.D, &request)
			f.mu.Lock()
			f.requests = append(f.requests, request.RequestType)
			respond := f.respond
			f.mu.Unlock()
			code, data, answer := 100, any(map[string]any{}), true
			if respond != nil {
				code, data, answer = respond(request.RequestType, request.RequestData)
			}
			if !answer {
				continue
			}
			f.send(7, map[string]any{
				"requestType":   request.RequestType,
				"requestId":     request.RequestID,
				"requestStatus": map[string]any{"result": code == 100, "code": code, "comment": "nope"},
				"responseData":  data,
			})
		}
	}
}

func (f *fakeServer) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func (f *fakeServer) dropConnection() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conn.UnderlyingConn().(*net.TCPConn).SetLinger(0)
	f.conn.UnderlyingConn().Close()
}

func dialFake(t *testing.T, f *fakeServer, responseTimeout time.Duration, cfg connectConfig) client {
	t.Helper()
	cfg.Address = f.address()
	c, err := dialGoobs(cfg, responseTimeout, quietLog())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func TestARealGoobsClientConnectsAndGetsAnAnswer(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) {
		return 100, map[string]any{"rpcVersion": 1, "obsVersion": "32.1.2", "obsWebSocketVersion": "5.7.0"}, true
	}
	c := dialFake(t, f, libraryResponseTimeout, connectConfig{})

	version, err := c.GetVersion(time.Second)

	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if version.RPCVersion != 1 || version.OBSVersion != "32.1.2" {
		t.Fatalf("version = %+v", version)
	}
}

func TestDialFailsFastWhenNothingListens(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	start := time.Now()
	_, err = dialGoobs(connectConfig{Address: address}, libraryResponseTimeout, quietLog())

	if err == nil {
		t.Fatal("expected a connection error")
	}
	if elapsed := time.Since(start); elapsed > connectTimeout {
		t.Fatalf("took %v", elapsed)
	}
}

func TestRecordStateEventsAreDelivered(t *testing.T) {
	f := newFakeServer(t)
	type state struct{ output, path string }
	got := make(chan state, 1)
	dialFake(t, f, libraryResponseTimeout, connectConfig{
		OnRecordState: func(output, path string) { got <- state{output, path} },
	})

	f.send(5, map[string]any{
		"eventType":   "RecordStateChanged",
		"eventIntent": 64,
		"eventData":   map[string]any{"outputActive": false, "outputState": OutputStopped, "outputPath": `C:\v\a.mkv`},
	})

	select {
	case event := <-got:
		if event.output != OutputStopped || event.path != `C:\v\a.mkv` {
			t.Fatalf("event = %+v", event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event never arrived")
	}
}

func TestARejectedRequestIsReportedAsARejection(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) { return 600, nil, true }
	c := dialFake(t, f, libraryResponseTimeout, connectConfig{})

	_, err := c.GetSceneItemID("Dota", "Game Capture", time.Second)

	if !isRejected(err) {
		t.Fatalf("err = %v, want a rejection", err)
	}
}

func TestAPerCallTimeoutReturnsInItsBudget(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) { return 0, nil, false }
	c := dialFake(t, f, 30*time.Second, connectConfig{})

	start := time.Now()
	_, err := c.GetRecordStatus(100 * time.Millisecond)

	if !errors.Is(err, errTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v against a 100 ms budget", elapsed)
	}
}

// With one request stuck, the next caller must fail inside its own budget instead of queueing behind
// it in the library.
func TestARequestStuckInFlightMakesLaterCallsFailFast(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) { return 0, nil, false }
	c := dialFake(t, f, 30*time.Second, connectConfig{})
	if _, err := c.GetRecordStatus(50 * time.Millisecond); !errors.Is(err, errTimeout) {
		t.Fatalf("err = %v", err)
	}

	start := time.Now()
	_, err := c.GetCurrentProgramScene(100 * time.Millisecond)

	if !errors.Is(err, errTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("took %v", elapsed)
	}
	if requests := f.seen(); len(requests) != 1 {
		t.Fatalf("requests sent = %v, want only the stuck one", requests)
	}
}

// A request that never got its turn, or got it too late to be answered, must say so, so the render probe
// doesn't read a busy connection as a renderer that refused to draw.
func TestARequestThatWaitedBehindAnotherTimesOutAsQueued(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) { return 0, nil, false }
	c := dialFake(t, f, 30*time.Second, connectConfig{})
	stuck := make(chan error, 1)
	go func() {
		_, err := c.GetRecordStatus(time.Second)
		stuck <- err
	}()
	time.Sleep(100 * time.Millisecond) // the first request holds the connection

	err := c.SaveSourceScreenshot("Dota", "png", `C:\x.png`, 64, 36, 100*time.Millisecond)

	if !errors.Is(err, errQueued) || !errors.Is(err, errTimeout) {
		t.Fatalf("err = %v, want a queued timeout", err)
	}
	if first := <-stuck; !errors.Is(first, errTimeout) || errors.Is(first, errQueued) {
		t.Fatalf("the request OBS had for its whole budget: err = %v, want a plain timeout", first)
	}
}

// The hazard this whole guard exists for: a response that lands after the library gave up has no
// reader, and would wedge goobs for good. The connection must be dropped instead.
func TestALateResponseCannotWedgeTheClient(t *testing.T) {
	f := newFakeServer(t)
	var requestID atomic.Value
	f.respond = func(requestType string, _ json.RawMessage) (int, any, bool) {
		requestID.Store(requestType)
		return 0, nil, false
	}
	lost := make(chan struct{})
	c := dialFake(t, f, 150*time.Millisecond, connectConfig{OnLost: func() { close(lost) }})

	if _, err := c.GetRecordStatus(time.Second); !errors.Is(err, errTimeout) && !errors.Is(err, errConnectionLost) {
		t.Fatalf("err = %v", err)
	}

	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("the session should be dropped once the library has timed out")
	}
	start := time.Now()
	if _, err := c.GetRecordStatus(time.Second); !errors.Is(err, errConnectionLost) {
		t.Fatalf("err = %v, want the session gone", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("a call on a dead session took %v", elapsed)
	}
}

func TestADroppedConnectionIsReportedImmediately(t *testing.T) {
	f := newFakeServer(t)
	lost := make(chan struct{})
	c := dialFake(t, f, 30*time.Second, connectConfig{OnLost: func() { close(lost) }})
	if _, err := c.GetVersion(time.Second); err != nil {
		t.Fatal(err)
	}

	f.dropConnection()

	select {
	case <-lost:
	case <-time.After(5 * time.Second):
		t.Fatal("the drop was not reported")
	}
}

func TestADropWhileARequestIsInFlightReleasesTheCaller(t *testing.T) {
	f := newFakeServer(t)
	entered := make(chan struct{})
	var once sync.Once
	f.respond = func(string, json.RawMessage) (int, any, bool) {
		once.Do(func() { close(entered) })
		return 0, nil, false
	}
	c := dialFake(t, f, 30*time.Second, connectConfig{})

	result := make(chan error, 1)
	go func() {
		_, err := c.GetRecordStatus(20 * time.Second)
		result <- err
	}()
	<-entered
	f.dropConnection()

	select {
	case err := <-result:
		if !errors.Is(err, errConnectionLost) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the caller stayed blocked after the connection dropped")
	}
}

func TestCloseReturnsPromptlyEvenWithARequestStuck(t *testing.T) {
	f := newFakeServer(t)
	f.respond = func(string, json.RawMessage) (int, any, bool) { return 0, nil, false }
	cfg := connectConfig{Address: f.address()}
	c, err := dialGoobs(cfg, 30*time.Second, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	c.GetRecordStatus(50 * time.Millisecond)

	done := make(chan struct{})
	go func() {
		c.Close()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked behind a stuck request")
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	f := newFakeServer(t)
	c := dialFake(t, f, libraryResponseTimeout, connectConfig{})

	c.Close()
	c.Close()
}

// A scale of 0 would come out of OBS's bounds calculation as NaN, so the fit always sends 1.
func TestFitSceneItemToCanvasSendsAUsableScale(t *testing.T) {
	f := newFakeServer(t)
	var sent atomic.Value
	f.respond = func(requestType string, data json.RawMessage) (int, any, bool) {
		sent.Store(string(data))
		return 100, map[string]any{}, true
	}
	c := dialFake(t, f, libraryResponseTimeout, connectConfig{})

	if err := c.FitSceneItemToCanvas("Dota", 7, canvasFit{BoundsWidth: 1920, BoundsHeight: 1080}, time.Second); err != nil {
		t.Fatal(err)
	}

	var request struct {
		SceneName          string `json:"sceneName"`
		SceneItemID        int    `json:"sceneItemId"`
		SceneItemTransform struct {
			ScaleX, ScaleY, BoundsWidth, BoundsHeight, Alignment, BoundsAlignment float64
			BoundsType                                                            string
		} `json:"sceneItemTransform"`
	}
	if err := json.Unmarshal([]byte(sent.Load().(string)), &request); err != nil {
		t.Fatal(err)
	}
	tr := request.SceneItemTransform
	if request.SceneName != "Dota" || request.SceneItemID != 7 || tr.ScaleX != 1 || tr.ScaleY != 1 ||
		tr.BoundsWidth != 1920 || tr.BoundsHeight != 1080 || tr.BoundsType != boundsScaleInner ||
		tr.Alignment != alignTopLeft || tr.BoundsAlignment != alignCenter {
		t.Fatalf("request = %+v", request)
	}
}
