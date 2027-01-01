package gsi

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/settings"
)

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fixture struct {
	receiver  *Receiver
	heartbeat *Heartbeat
	settings  *settings.Store
	mu        sync.Mutex
	frames    []Frame
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := settings.Load(t.TempDir(), `C:\videos`, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	var nanos atomic.Int64
	clk := clock.New(func() int64 { return nanos.Add(1) }, func() int64 { return 1_000 })
	f := &fixture{heartbeat: NewHeartbeat(clk), settings: store}
	f.receiver = New(Options{
		Settings:  store,
		Heartbeat: f.heartbeat,
		Clock:     clk,
		Logger:    quietLog(),
		OnFrame: func(frame Frame) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.frames = append(f.frames, frame)
		},
	})
	return f
}

func (f *fixture) delivered() []Frame {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Frame(nil), f.frames...)
}

func (f *fixture) setToken(t *testing.T, token string) {
	t.Helper()
	if err := f.settings.Update(func(s *settings.Settings) { s.GSIAuthToken = token }); err != nil {
		t.Fatal(err)
	}
}

func post(handler http.Handler, target string, body io.Reader) int {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target, body))
	return rec.Code
}

func TestFramesAreCounted(t *testing.T) {
	f := newFixture(t)
	handler := f.receiver.Handler()
	for range 3 {
		if got := post(handler, "/gsi", strings.NewReader(`{"map":{}}`)); got != http.StatusOK {
			t.Fatalf("status = %d, want %d", got, http.StatusOK)
		}
	}
	if got := f.receiver.Frames(); got != 3 {
		t.Fatalf("Frames = %d, want 3", got)
	}
}

func TestFramesPostedConcurrentlyAreAllCounted(t *testing.T) {
	f := newFixture(t)
	handler := f.receiver.Handler()
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { post(handler, "/gsi", strings.NewReader("{}")) })
	}
	wg.Wait()
	if got := f.receiver.Frames(); got != 50 {
		t.Fatalf("Frames = %d, want 50", got)
	}
}

func TestOversizedFrameIsRefusedAndNotCounted(t *testing.T) {
	f := newFixture(t)
	body := bytes.NewReader(make([]byte, maxFrameBytes+1))
	if got := post(f.receiver.Handler(), "/gsi", body); got != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d", got, http.StatusRequestEntityTooLarge)
	}
	if got := f.receiver.Frames(); got != 0 {
		t.Fatalf("Frames = %d, want 0", got)
	}
}

func TestOnlyPostToGsiIsServed(t *testing.T) {
	f := newFixture(t)
	handler := f.receiver.Handler()

	if got := post(handler, "/health", strings.NewReader("{}")); got != http.StatusNotFound {
		t.Fatalf("POST /health: status = %d, want %d", got, http.StatusNotFound)
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/gsi", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /gsi: status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}

	if got := f.receiver.Frames(); got != 0 {
		t.Fatalf("Frames = %d, want 0", got)
	}
}

func readFixture(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("testdata/game_in_progress.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

const inProgress = `{"map":{"game_state":"DOTA_GAMERULES_STATE_GAME_IN_PROGRESS"}`

func TestRealFrameMarksTheHeartbeatAndDrivesTheFSM(t *testing.T) {
	f := newFixture(t)

	if got := post(f.receiver.Handler(), "/gsi", strings.NewReader(readFixture(t))); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}

	if !f.heartbeat.IsAlive() {
		t.Error("a successful POST must mark the heartbeat alive")
	}
	frames := f.delivered()
	if len(frames) != 1 {
		t.Fatalf("frames = %d, want 1", len(frames))
	}
	if frames[0].GameState != "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS" || frames[0].Kills != 8 || !frames[0].HeroPresent {
		t.Fatalf("frame = %+v", frames[0])
	}
}

func TestGarbageBodyStillAcksAndMarksTheHeartbeatButDoesNotDriveTheFSM(t *testing.T) {
	f := newFixture(t)

	if got := post(f.receiver.Handler(), "/gsi", strings.NewReader("}{not json")); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}

	if !f.heartbeat.IsAlive() {
		t.Error("the heartbeat is marked before parsing")
	}
	if len(f.delivered()) != 0 {
		t.Error("a body that doesn't parse must never reach the FSM")
	}
}

func TestEmptyBodyAcksAndMarksTheHeartbeatButDoesNotDriveTheFSM(t *testing.T) {
	f := newFixture(t)

	if got := post(f.receiver.Handler(), "/gsi", http.NoBody); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}

	if !f.heartbeat.IsAlive() {
		t.Error("an empty keep-alive ping must mark the heartbeat")
	}
	if len(f.delivered()) != 0 {
		t.Error("an empty body must not reach the FSM")
	}
}

func TestMatchingAuthTokenDrivesTheFSM(t *testing.T) {
	f := newFixture(t)
	f.setToken(t, "secret-tok")

	post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`,"auth":{"token":"secret-tok"}}`))

	if len(f.delivered()) != 1 {
		t.Fatal("an authorized frame must reach the FSM")
	}
	if got := f.heartbeat.LastAuthorizedFrameAgoMillis(); got >= 5_000 {
		t.Fatalf("watchdog heartbeat = %d ms ago", got)
	}
}

// A spoofed frame still shows GSI alive for the UI, but it can't reach the FSM, and it must not
// credit the watchdog's clock or a flood of spoofed posts could keep a dead recording going.
func TestMismatchedAuthTokenAcksButDropsTheFrame(t *testing.T) {
	f := newFixture(t)
	f.setToken(t, "secret-tok")

	if got := post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`,"auth":{"token":"WRONG"}}`)); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}

	if !f.heartbeat.IsAlive() {
		t.Error("the raw heartbeat is marked before the auth check")
	}
	if len(f.delivered()) != 0 {
		t.Error("a spoofed frame must never reach the FSM")
	}
	if got := f.heartbeat.LastAuthorizedFrameAgoMillis(); got != math.MaxInt64 {
		t.Errorf("watchdog heartbeat = %d, want never", got)
	}
	if got := f.receiver.Frames(); got != 0 {
		t.Errorf("Frames = %d, want 0", got)
	}
}

func TestMissingAuthTokenIsDroppedWhenATokenIsConfigured(t *testing.T) {
	f := newFixture(t)
	f.setToken(t, "secret-tok")

	post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`}`))

	if len(f.delivered()) != 0 {
		t.Error("a frame with no token must be dropped when one is configured")
	}
}

func TestBlankConfiguredTokenAcceptsEveryFrame(t *testing.T) {
	f := newFixture(t)

	post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`,"auth":{"token":"anything"}}`))

	if len(f.delivered()) != 1 {
		t.Error("a half-configured install must never go dark")
	}
}

func TestAcceptedFrameCapturesTheAccountID(t *testing.T) {
	f := newFixture(t)

	post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`,"player":{"accountid":"96828122"}}`))

	got := f.settings.Get().AccountID
	if got == nil || *got != 96828122 {
		t.Fatalf("account id = %v", got)
	}
	if len(f.delivered()) != 1 {
		t.Error("the frame must still reach the FSM")
	}
}

func TestCapturedAccountIDIsNotOverwritten(t *testing.T) {
	f := newFixture(t)
	handler := f.receiver.Handler()

	post(handler, "/gsi", strings.NewReader(inProgress+`,"player":{"accountid":"1"}}`))
	post(handler, "/gsi", strings.NewReader(inProgress+`,"player":{"accountid":"2"}}`))

	if got := f.settings.Get().AccountID; got == nil || *got != 1 {
		t.Fatalf("account id = %v, want the first one kept", got)
	}
}

func TestMismatchedAuthDoesNotCaptureTheAccountID(t *testing.T) {
	f := newFixture(t)
	f.setToken(t, "secret-tok")

	post(f.receiver.Handler(), "/gsi", strings.NewReader(inProgress+`,"auth":{"token":"WRONG"},"player":{"accountid":"96828122"}}`))

	if got := f.settings.Get().AccountID; got != nil {
		t.Fatalf("account id = %d, want none", *got)
	}
}

// An FSM failure must not break the feed: Dota discards the response anyway.
func TestPanicWhileDrivingTheFSMStillAcks(t *testing.T) {
	f := newFixture(t)
	r := New(Options{
		Settings:  f.settings,
		Heartbeat: f.heartbeat,
		Clock:     clock.System(),
		Logger:    quietLog(),
		OnFrame:   func(Frame) { panic("boom") },
	})

	if got := post(r.Handler(), "/gsi", strings.NewReader("{}")); got != http.StatusOK {
		t.Fatalf("status = %d", got)
	}
}

func parseFrame(t *testing.T, body string) Frame {
	t.Helper()
	var payload Payload
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	return payload.Frame(1_700_000_000_000, 5_000_000_000)
}

func parseAccount(t *testing.T, id string) (int64, bool) {
	t.Helper()
	var payload Payload
	if err := json.Unmarshal([]byte(`{"player":{"accountid":`+id+`}}`), &payload); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	return payload.AccountID()
}

// Parsing the real captured frame locks the mapping to the wire, not to the docs.
func TestMapsARealFrameFieldForField(t *testing.T) {
	frame := parseFrame(t, readFixture(t))

	want := Frame{
		WallClockMillis: 1_700_000_000_000,
		MonotonicNanos:  5_000_000_000,
		GameState:       "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS",
		GameClock:       167,
		HeroPresent:     true,
		Alive:           true,
		PlayerPresent:   true,
		MapName:         "hero_demo_main",
		Hero:            "npc_dota_hero_drow_ranger",
		HeroID:          6,
		Activity:        "playing",
		Kills:           8,
		RadiantScore:    8,
	}
	if frame != want {
		t.Fatalf("frame = %+v\nwant    %+v", frame, want)
	}
	if !frame.IsHeroDemo() {
		t.Error("hero_demo_main is the Hero Demo signal")
	}
}

// These are the maps the demo addon ships (dota_addons/hero_demo/maps); Dota picks among them.
func TestEveryHeroDemoMapReadsAsHeroDemo(t *testing.T) {
	for _, name := range []string{"hero_demo_main", "hero_demo_frostivus", "hero_demo_winter", "hero_demo_spring", "hero_demo_desert"} {
		if !(Frame{MapName: name}).IsHeroDemo() {
			t.Errorf("%s must read as Hero Demo", name)
		}
	}
	for _, name := range []string{"start", "dota", ""} {
		if (Frame{MapName: name}).IsHeroDemo() {
			t.Errorf("%q must not read as Hero Demo", name)
		}
	}
}

func TestAbsentHeroAndPlayerBlocksYieldSafeDefaults(t *testing.T) {
	frame := parseFrame(t, `{
		"provider": {"name": "Dota 2", "appid": 570},
		"map": {"matchid": "0", "clock_time": -75, "game_state": "DOTA_GAMERULES_STATE_HERO_SELECTION", "paused": false}
	}`)

	if frame.HeroPresent || frame.PlayerPresent {
		t.Errorf("frame = %+v", frame)
	}
	if frame.Alive {
		t.Error("an absent hero must not read as alive")
	}
	if frame.Hero != "" || frame.Activity != "" || frame.MapName != "" {
		t.Errorf("frame = %+v", frame)
	}
	if frame.IsHeroDemo() {
		t.Error("no map name reads as non-demo")
	}
	if frame.GameClock != -75 {
		t.Errorf("clock = %d: negative pre-horn values are carried through", frame.GameClock)
	}
	if frame.Kills != 0 {
		t.Errorf("kills = %d", frame.Kills)
	}
}

func TestAbsentGameStateMapsToUnknown(t *testing.T) {
	for _, body := range []string{`{"map": {}}`, `{}`} {
		if got := parseFrame(t, body).GameState; got != UnknownState {
			t.Errorf("%s: state = %q", body, got)
		}
	}
}

func TestMatchIDParsingHandlesBlankAbsentAndNonNumeric(t *testing.T) {
	for input, want := range map[string]int64{
		"0":            0,
		"7654321098":   7654321098,
		"":             0,
		"  ":           0,
		"not-a-number": 0,
	} {
		if got := ParseMatchID(input); got != want {
			t.Errorf("ParseMatchID(%q) = %d, want %d", input, got, want)
		}
	}
}

func TestAccountIDParsingHandlesNumericBlankAbsentAndNonNumeric(t *testing.T) {
	if got, ok := parseAccount(t, `" 96828122 "`); !ok || got != 96828122 {
		t.Errorf("got %d, %v", got, ok)
	}
	for _, input := range []string{`""`, `"nope"`} {
		if _, ok := parseAccount(t, input); ok {
			t.Errorf("%s parsed as an account id", input)
		}
	}
	var empty Payload
	if _, ok := empty.AccountID(); ok {
		t.Error("an absent player block has no account id")
	}
}

func TestAccountIDParsingRejectsOutOfRangeValues(t *testing.T) {
	for _, input := range []string{`"0"`, `"-5"`, `"4294967296"`, `"99999999999"`} {
		if _, ok := parseAccount(t, input); ok {
			t.Errorf("%s parsed as an account id", input)
		}
	}
	for input, want := range map[string]int64{`"1"`: 1, `"4294967295"`: 0xFFFFFFFF} {
		if got, ok := parseAccount(t, input); !ok || got != want {
			t.Errorf("%s = %d, %v", input, got, ok)
		}
	}
}

// Dota's GSI JSON is version-volatile, and these are the coercions the 0.1.x parser (Jackson) applied
// silently: a value changing representation between client versions must not kill the feed.
func TestScalarFieldsTolerateARepresentationChange(t *testing.T) {
	frame := parseFrame(t, `{
		"map": {"matchid": 7654321098, "clock_time": "12", "game_time": 3.5, "paused": 1,
		        "radiant_score": 2.9, "game_state": "X", "win_team": null},
		"player": {"kills": "4", "deaths": 1.0},
		"hero": {"id": "6", "alive": "true", "name": null}
	}`)

	want := Frame{
		WallClockMillis: 1_700_000_000_000,
		MonotonicNanos:  5_000_000_000,
		GameState:       "X",
		GameClock:       12,
		Paused:          true,
		MatchID:         7654321098,
		RadiantScore:    2,
		PlayerPresent:   true,
		Kills:           4,
		Deaths:          1,
		HeroPresent:     true,
		Alive:           true,
		HeroID:          6,
	}
	if frame != want {
		t.Fatalf("frame = %+v\nwant    %+v", frame, want)
	}
}

func TestAStructuralMismatchFailsTheFrame(t *testing.T) {
	for _, body := range []string{
		`{"map": {"clock_time": {}}}`,
		`{"map": {"clock_time": "soon"}}`,
		`{"hero": {"alive": []}}`,
		`{"map": {"game_state": {}}}`,
		`{"map": "nope"}`,
	} {
		var payload Payload
		if err := json.Unmarshal([]byte(body), &payload); err == nil {
			t.Errorf("%s: decoded without an error", body)
		}
	}
}

func TestHeartbeatStartsDeadAndNeverSeen(t *testing.T) {
	h := NewHeartbeat(clock.System())

	if h.IsAlive() {
		t.Error("no frame yet: not alive")
	}
	if got := h.LastAuthorizedFrameAgoMillis(); got != math.MaxInt64 {
		t.Errorf("authorized ago = %d", got)
	}
}

func TestHeartbeatTracksTheAliveWindowAndTheAuthorizedFrame(t *testing.T) {
	var nanos, wall int64 = 0, 1_000
	h := NewHeartbeat(clock.New(func() int64 { return nanos }, func() int64 { return wall }))

	h.Mark()
	h.MarkAuthorized()
	if !h.IsAlive() {
		t.Error("a fresh frame is alive")
	}

	nanos += 7_000_000_000
	wall += 7_000
	if h.IsAlive() {
		t.Error("7 s of silence is past the 5 s window")
	}
	if got := h.LastAuthorizedFrameAgoMillis(); got != 7_000 {
		t.Errorf("authorized ago = %d", got)
	}
}

// The watchdog's silence is measured on the monotonic clock: a wall clock step forward must never
// make a healthy recording look silent.
func TestAuthorizedFrameAgeIgnoresAWallClockStep(t *testing.T) {
	var nanos, wall int64 = 0, 1_000_000
	h := NewHeartbeat(clock.New(func() int64 { return nanos }, func() int64 { return wall }))
	h.MarkAuthorized()

	wall += 3_600_000
	nanos += 100_000_000

	if got := h.LastAuthorizedFrameAgoMillis(); got != 100 {
		t.Fatalf("authorized ago = %d ms, want 100", got)
	}
}

// watchedFrame is what Dota sends while the user watches a game: everyone's blocks, nested by team.
const watchedFrame = `{
	"map": {"name": "start", "matchid": "777", "game_state": "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS"},
	"player": {
		"team2": {"player0": {"steamid": "76561190000000001", "accountid": "11", "name": "someone", "activity": "playing", "kills": 4}},
		"team3": {"player5": {"steamid": "76561190000000002", "accountid": "22", "name": "someone else", "activity": "playing", "kills": 2}}
	},
	"hero": {
		"team2": {"player0": {"id": 6, "name": "npc_dota_hero_drow_ranger", "alive": true}},
		"team3": {"player5": {"id": 2, "name": "npc_dota_hero_axe", "alive": false}}
	}
}`

func TestBlocksNestedByTeamReadAsSpectatingWithNoPlayerOfTheUsersOwn(t *testing.T) {
	want := Frame{
		WallClockMillis: 1_700_000_000_000,
		MonotonicNanos:  5_000_000_000,
		GameState:       "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS",
		MatchID:         777,
		MapName:         "start",
		Spectating:      true,
	}
	if got := parseFrame(t, watchedFrame); got != want {
		t.Fatalf("frame = %+v\nwant    %+v", got, want)
	}
}

func TestSpectatingNeedsATeamWithPlayersAndNoHeroOfTheUsersOwn(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		want bool
	}{
		"only the player block":       {`{"player": {"team2": {"player0": {"kills": 1}}}}`, true},
		"only the hero block":         {`{"hero": {"team3": {"player7": {"id": 2}}}}`, true},
		"one team empty":              {`{"player": {"team2": {}, "team3": {"player5": {}}}}`, true},
		"no blocks":                   {`{"map": {"matchid": "1"}}`, false},
		"empty blocks":                {`{"player": {}, "hero": {}}`, false},
		"a player of their own":       {`{"player": {"activity": "playing", "team_name": "radiant"}, "hero": {"id": -1}}`, false},
		"a hero of their own as well": {`{"player": {"team2": {"player0": {}}}, "hero": {"name": "npc_dota_hero_axe"}}`, false},
		"both teams empty":            {`{"player": {"team2": {}, "team3": {}}}`, false},
		"a team that is null":         {`{"player": {"team2": null}}`, false},
		"a team that is a string":     {`{"player": {"team2": "radiant"}}`, false},
		"a team that is a number":     {`{"hero": {"team2": 2}}`, false},
		"a team that is a list":       {`{"hero": {"team3": [{"player0": {}}]}}`, false},
		"players that are no objects": {`{"player": {"team2": {"player0": 1, "player1": null}}}`, false},
		"a team of something else":    {`{"player": {"team2": {"score": {}}}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := parseFrame(t, c.body).Spectating; got != c.want {
				t.Fatalf("spectating = %v, want %v", got, c.want)
			}
		})
	}
}

func TestTheShapeOfARunningGameWithNoHeroIsLoggedOncePerMatch(t *testing.T) {
	f := newFixture(t)
	var logs bytes.Buffer
	f.receiver.log = slog.New(slog.NewTextHandler(&logs, nil))
	send := func(body string) { post(f.receiver.Handler(), "/gsi", strings.NewReader(body)) }
	lines := func() int { return strings.Count(logs.String(), "without a hero") }

	send(readFixture(t)) // the user's own hero is in it
	send(`{"map": {"matchid": "777", "game_state": "DOTA_GAMERULES_STATE_HERO_SELECTION"}}`)
	if lines() != 0 {
		t.Fatalf("logged a frame that isn't worth it: %s", logs.String())
	}

	send(watchedFrame)
	send(watchedFrame)
	if lines() != 1 {
		t.Fatalf("lines = %d, want one for the match", lines())
	}
	if got := logs.String(); !strings.Contains(got, `spectating=true player_keys="team2 team3" hero_keys="team2 team3"`) {
		t.Fatalf("log = %s", got)
	}
	if strings.Contains(logs.String(), "someone") || strings.Contains(logs.String(), "7656119") {
		t.Fatal("the log holds values, not just names")
	}

	send(`{"map": {"matchid": "0", "game_state": "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS"}, "player": {"team_name": "x", "activity": "playing"}}`)
	if got := logs.String(); lines() != 2 || !strings.Contains(got, `player_keys="activity team_name" hero_keys="no block"`) {
		t.Fatalf("log = %s", got)
	}
}
