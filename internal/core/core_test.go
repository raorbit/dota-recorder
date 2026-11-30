package core

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/raorbit/dota-recorder-go/internal/bridge"
	"github.com/raorbit/dota-recorder-go/internal/retention"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

var background = context.Background()

const testBridgeToken = "test-token"

// noOpenDota is an address nothing listens on, for a test that must never reach the real OpenDota.
const noOpenDota = "http://127.0.0.1:1"

// openDotaStub answers every match lookup with 404, as OpenDota does for a match it hasn't parsed
// yet, and counts the lookups.
type openDotaStub struct {
	server  *httptest.Server
	lookups atomic.Int64
	paths   sync.Map
}

func newOpenDotaStub(t *testing.T) *openDotaStub {
	t.Helper()
	stub := &openDotaStub{}
	stub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stub.paths.Store(r.URL.Path, true)
		stub.lookups.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(stub.server.Close)
	return stub
}

func startDryRun(t *testing.T, dir string) *Core {
	t.Helper()
	return startDryRunAgainst(t, dir, newOpenDotaStub(t).server.URL)
}

func startDryRunAgainst(t *testing.T, dir, openDotaURL string) *Core {
	t.Helper()
	c, err := Start(Options{
		DataDir:         filepath.Join(dir, "data"),
		DatabasePath:    filepath.Join(dir, "data", "dota-recorder.sqlite"),
		DefaultVideoDir: filepath.Join(dir, "video"),
		DryRun:          true,
		OpenDotaURL:     openDotaURL,
		GSIPort:         3223,
		BridgeToken:     testBridgeToken,
		Version:         "1.2.3",
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(c.Shutdown)
	return c
}

type replay struct {
	t         *testing.T
	url       string
	timestamp int64
}

func newReplay(t *testing.T, c *Core) *replay {
	t.Helper()
	server := httptest.NewServer(c.GSIHandler())
	t.Cleanup(server.Close)
	return &replay{t: t, url: server.URL + "/gsi", timestamp: 1781827370}
}

type frameOptions struct {
	gameState     string
	kills, deaths int
	clock         int
}

func (r *replay) post(o frameOptions) {
	r.t.Helper()
	r.timestamp++
	body, err := json.Marshal(map[string]any{
		"provider": map[string]any{"name": "Dota 2", "appid": 570, "version": 48, "timestamp": r.timestamp},
		"map": map[string]any{
			"name": "start", "matchid": "7891234567", "game_time": o.clock + 90, "clock_time": o.clock,
			"game_state": "DOTA_GAMERULES_STATE_" + o.gameState, "paused": false, "win_team": "none",
		},
		"player": map[string]any{
			"accountid": "123456789", "activity": "playing", "kills": o.kills, "deaths": o.deaths, "assists": 0,
		},
		"hero": map[string]any{"id": 6, "name": "npc_dota_hero_drow_ranger", "alive": true},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	response, err := http.Post(r.url, "application/json", bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		r.t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestADryRunMatchIsJournaledThenEndsAsARowWithItsMarkersAndNoVideo(t *testing.T) {
	c := startDryRun(t, t.TempDir())
	if c.live != nil {
		t.Fatal("a dry run must never build the OBS side")
	}
	match := newReplay(t, c)

	match.post(frameOptions{gameState: "HERO_SELECTION", clock: -75})
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})

	unfinished, err := c.db.FindUnfinished(background)
	if err != nil || len(unfinished) != 1 {
		t.Fatalf("journal = %d rows, err = %v", len(unfinished), err)
	}

	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", kills: 1, clock: 120})
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", kills: 2, clock: 210})
	match.post(frameOptions{gameState: "POST_GAME", kills: 2, clock: 420})

	matches, err := c.db.FindAllMatches(background)
	if err != nil || len(matches) != 1 {
		t.Fatalf("matches = %d, err = %v", len(matches), err)
	}
	row := matches[0]
	if row.VideoPath != "" || row.ThumbPath != "" {
		t.Errorf("video = %q, thumb = %q", row.VideoPath, row.ThumbPath)
	}
	if row.Hero != "npc_dota_hero_drow_ranger" {
		t.Errorf("hero = %q", row.Hero)
	}
	if row.DotaMatchID == nil || *row.DotaMatchID != 7891234567 {
		t.Errorf("match id = %v", row.DotaMatchID)
	}
	markers, err := c.db.FindMarkers(background, row.ID)
	if err != nil || len(markers) != 2 {
		t.Fatalf("markers = %v, err = %v", markers, err)
	}
	unfinished, err = c.db.FindUnfinished(background)
	if err != nil || len(unfinished) != 0 {
		t.Fatalf("journal = %d rows, err = %v", len(unfinished), err)
	}
	if c.machine.HasPendingOrphanedStop() {
		t.Fatal("a dry run has no output to retain")
	}
}

func TestStartMakesTheVideoFolderOBSWillWriteInto(t *testing.T) {
	dir := t.TempDir()

	startDryRun(t, dir)

	if info, err := os.Stat(filepath.Join(dir, "video")); err != nil || !info.IsDir() {
		t.Fatalf("info = %v, err = %v", info, err)
	}
}

func TestAJournalLeftByACrashIsSettledBeforeStartReturns(t *testing.T) {
	dir := t.TempDir()
	db, err := store.OpenMigrated(background, filepath.Join(dir, "data", "dota-recorder.sqlite"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	matchID := int64(1234)
	if err := db.OpenSession(background, store.Session{
		SessionID: "left-behind", SurrogateID: "s", State: "recording", DotaMatchID: &matchID, Hero: "axe",
		RecordConfirmedWallMs: 1_000, RecordStartedWallMs: 1_000, OpenedAt: 1_000, UpdatedAt: 61_000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	c := startDryRun(t, dir)

	unfinished, err := c.db.FindUnfinished(background)
	if err != nil || len(unfinished) != 0 {
		t.Fatalf("journal = %d rows, err = %v", len(unfinished), err)
	}
	matches, err := c.db.FindAllMatches(background)
	if err != nil || len(matches) != 1 {
		t.Fatalf("matches = %d, err = %v", len(matches), err)
	}
	if matches[0].DurationS == nil || *matches[0].DurationS != 60 {
		t.Fatalf("duration = %v", matches[0].DurationS)
	}
}

func TestShutdownIsPromptWithNothingRecording(t *testing.T) {
	dir := t.TempDir()
	c, err := Start(Options{
		DataDir:         filepath.Join(dir, "data"),
		DatabasePath:    filepath.Join(dir, "data", "dota-recorder.sqlite"),
		DefaultVideoDir: filepath.Join(dir, "video"),
		DryRun:          true,
		OpenDotaURL:     noOpenDota,
		BridgeToken:     testBridgeToken,
		Version:         "1.2.3",
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	c.Shutdown()

	if elapsed := time.Since(started); elapsed >= shutdownGrace {
		t.Fatalf("shutdown took %v", elapsed)
	}
}

func TestStartRefusesToRunWithoutABridgeToken(t *testing.T) {
	dir := t.TempDir()
	c, err := Start(Options{
		DataDir:         filepath.Join(dir, "data"),
		DatabasePath:    filepath.Join(dir, "data", "dota-recorder.sqlite"),
		DefaultVideoDir: filepath.Join(dir, "video"),
		DryRun:          true,
		OpenDotaURL:     noOpenDota,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err == nil {
		c.Shutdown()
		t.Fatal("Start with no bridge token succeeded; the window's API must not run open")
	}
	// The database has to be closed again, or the temp folder can't be removed.
	if err := os.Remove(filepath.Join(dir, "data", "dota-recorder.sqlite")); err != nil {
		t.Fatalf("the database was left open: %v", err)
	}
}

// bridgeGet reads a route of the window's API the way the window does.
func bridgeGet[T any](t *testing.T, c *Core, path string) T {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set(bridge.TokenHeader, testBridgeToken)
	recorder := httptest.NewRecorder()
	c.BridgeHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s = %d (%s)", path, recorder.Code, recorder.Body.String())
	}
	var body T
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %s: %v (%s)", path, err, recorder.Body.String())
	}
	return body
}

func TestTheWindowSeesTheMatchTheRecorderWrote(t *testing.T) {
	c := startDryRun(t, t.TempDir())
	match := newReplay(t, c)

	if got := bridgeGet[bridge.StatusSnapshot](t, c, "/status"); got.GSI.Connected || got.FSM.State != "IDLE" {
		t.Fatalf("status before any frame = %+v", got)
	}

	match.post(frameOptions{gameState: "HERO_SELECTION", clock: -75})
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})

	during := bridgeGet[bridge.StatusSnapshot](t, c, "/status")
	if !during.GSI.Connected || during.FSM.State != "RECORDING" {
		t.Fatalf("status mid-match = %+v", during)
	}
	if direct := c.Status(); direct.FSM != during.FSM || direct.GSI.Connected != during.GSI.Connected {
		t.Fatalf("the route and Status disagree: %+v and %+v", during, direct)
	}

	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", kills: 1, clock: 120})
	match.post(frameOptions{gameState: "POST_GAME", kills: 1, clock: 420})

	type row struct {
		ID   int64  `json:"id"`
		Hero string `json:"hero"`
	}
	matches := bridgeGet[[]row](t, c, "/matches")
	if len(matches) != 1 || matches[0].Hero != "npc_dota_hero_drow_ranger" {
		t.Fatalf("matches = %+v", matches)
	}
	markers := bridgeGet[[]map[string]any](t, c, "/matches/"+strconv.FormatInt(matches[0].ID, 10)+"/markers")
	if len(markers) != 1 {
		t.Fatalf("markers = %v", markers)
	}
	if got := bridgeGet[bridge.StatusSnapshot](t, c, "/status"); got.FSM.State != "IDLE" {
		t.Fatalf("status after the match = %+v", got)
	}
}

func dialBridge(t *testing.T, c *Core) *websocket.Conn {
	t.Helper()
	server := httptest.NewServer(c.BridgeHandler())
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(background, 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws?token="+testBridgeToken, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

// readFrame returns the next frame's type and payload.
func readFrame(t *testing.T, conn *websocket.Conn) (string, map[string]any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(background, 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		return "", nil, err
	}
	var frame struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		t.Fatalf("frame: %v (%s)", err, data)
	}
	return frame.Type, frame.Payload, nil
}

// The library has no poll: without this frame a window left open would not show the match it just
// watched being recorded.
func TestAFinishedMatchIsAnnouncedToAnOpenWindow(t *testing.T) {
	c := startDryRun(t, t.TempDir())
	conn := dialBridge(t, c)
	if kind, _, err := readFrame(t, conn); err != nil || kind != "status" {
		t.Fatalf("first frame = %q, err = %v", kind, err)
	}
	match := newReplay(t, c)

	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", kills: 1, clock: 120})
	match.post(frameOptions{gameState: "POST_GAME", kills: 1, clock: 420})

	for {
		kind, payload, err := readFrame(t, conn)
		if err != nil {
			t.Fatalf("no match.recorded frame arrived: %v", err)
		}
		if kind != "match.recorded" {
			continue
		}
		if payload["hero"] != "npc_dota_hero_drow_ranger" || payload["markerCount"] != float64(1) || payload["id"] == nil {
			t.Fatalf("payload = %v", payload)
		}
		return
	}
}

func TestShutdownDisconnectsAnOpenWindow(t *testing.T) {
	dir := t.TempDir()
	c, err := Start(Options{
		DataDir:         filepath.Join(dir, "data"),
		DatabasePath:    filepath.Join(dir, "data", "dota-recorder.sqlite"),
		DefaultVideoDir: filepath.Join(dir, "video"),
		DryRun:          true,
		OpenDotaURL:     noOpenDota,
		BridgeToken:     testBridgeToken,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	conn := dialBridge(t, c)
	if _, _, err := readFrame(t, conn); err != nil {
		t.Fatal(err)
	}

	c.Shutdown()

	if _, _, err := readFrame(t, conn); err == nil {
		t.Fatal("the window's socket was still open after Shutdown")
	}
}

// A dry run has no video to cut, so the refusal is the proof: it comes from the clip service, with
// its reason, rather than from a route with nothing behind it.
func TestTheWindowsClipRequestReachesTheClipService(t *testing.T) {
	c := startDryRun(t, t.TempDir())
	match := newReplay(t, c)
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})
	match.post(frameOptions{gameState: "POST_GAME", clock: 420})
	matches, err := c.db.FindAllMatches(background)
	if err != nil || len(matches) != 1 {
		t.Fatalf("matches = %d, err = %v", len(matches), err)
	}

	request := httptest.NewRequest(http.MethodPost, "/matches/"+strconv.FormatInt(matches[0].ID, 10)+"/clips",
		strings.NewReader(`{"startOffsetS": 5, "endOffsetS": 15}`))
	request.Header.Set(bridge.TokenHeader, testBridgeToken)
	recorder := httptest.NewRecorder()
	c.BridgeHandler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "no recorded video") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

// 0.1.x left a new match waiting up to a minute for the enricher's next poll.
func TestAFinishedMatchIsLookedUpWithoutWaitingForThePoll(t *testing.T) {
	openDota := newOpenDotaStub(t)
	c := startDryRunAgainst(t, t.TempDir(), openDota.server.URL)
	match := newReplay(t, c)

	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})
	match.post(frameOptions{gameState: "POST_GAME", clock: 420})

	deadline := time.Now().Add(5 * time.Second)
	for openDota.lookups.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the match was never looked up")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, asked := openDota.paths.Load("/api/matches/7891234567"); !asked {
		t.Fatal("the lookup was not for the match that was just recorded")
	}
	// OpenDota doesn't have it yet, so the row waits its turn rather than failing.
	matches, err := c.db.FindAllMatches(background)
	if err != nil || len(matches) != 1 || matches[0].EnrichmentState != "pending" {
		t.Fatalf("matches = %+v, err = %v", matches, err)
	}
}

// A dry run watches matches another app is recording, and may be shown that app's library. Sweeping or
// archiving there would delete or move recordings that aren't this app's to manage.
func TestADryRunNeverRunsRetention(t *testing.T) {
	c := startDryRun(t, t.TempDir())

	if c.sweeper != nil {
		t.Fatal("a dry run built the retention sweeper")
	}
	if got := c.Status().Storage.LowDisk; got != nil {
		t.Fatalf("low disk = %+v from a recorder with no free-space check", got)
	}
}

func TestALowDiskObservationKeepsItsFieldsInTheStatus(t *testing.T) {
	if got := lowDiskStatus(nil); got != nil {
		t.Fatalf("a healthy drive became %+v", got)
	}

	got := lowDiskStatus(&retention.LowDisk{FreeBytes: 1 << 30, ThresholdBytes: 5 << 30, Message: "Low disk space", ObservedAtMs: 7})

	want := bridge.LowDisk{FreeBytes: 1 << 30, ThresholdBytes: 5 << 30, Message: "Low disk space", ObservedAtMs: 7}
	if got == nil || *got != want {
		t.Fatalf("status = %+v, want %+v", got, want)
	}
}

// The settings pages open in a dry run too, where there is no OBS to ask.
func TestADryRunAnswersTheSettingsPagesWithNothingFromOBS(t *testing.T) {
	c := startDryRun(t, t.TempDir())

	preview := bridgeGet[map[string]any](t, c, "/obs/preview")
	if value, present := preview["dataUri"]; !present || value != nil {
		t.Fatalf("preview = %v, want an explicit null frame", preview)
	}
	if inputs := bridgeGet[[]any](t, c, "/audio/inputs?kind=input"); len(inputs) != 0 {
		t.Fatalf("inputs = %v, want none", inputs)
	}
}

// The cfg the window offers has to carry the token the receiver will check, or a hand-installed cfg
// would have every frame dropped.
func TestTheManualGSICfgCarriesTheTokenTheReceiverChecks(t *testing.T) {
	c := startDryRun(t, t.TempDir())

	request := httptest.NewRequest(http.MethodPost, "/setup/gsi/install-manual", nil)
	request.Header.Set(bridge.TokenHeader, testBridgeToken)
	recorder := httptest.NewRecorder()
	c.BridgeHandler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", recorder.Code, recorder.Body.String())
	}
	var manual struct {
		CfgBody   string  `json:"cfgBody"`
		TargetDir *string `json:"targetDir"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &manual); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(manual.CfgBody, "http://127.0.0.1:3223/gsi") || manual.TargetDir != nil {
		t.Fatalf("cfg = %s, target = %v", manual.CfgBody, manual.TargetDir)
	}

	// Preparing the cfg saved its token, so a frame without it no longer drives the recorder.
	match := newReplay(t, c)
	match.post(frameOptions{gameState: "GAME_IN_PROGRESS", clock: 30})
	if got := c.Status().FSM.State; got != "IDLE" {
		t.Fatalf("state = %s: a frame without the installed token started a recording", got)
	}
}
