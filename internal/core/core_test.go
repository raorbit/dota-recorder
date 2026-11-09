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
	"testing"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

var background = context.Background()

func startDryRun(t *testing.T, dir string) *Core {
	t.Helper()
	c, err := Start(Options{
		DataDir:         filepath.Join(dir, "data"),
		DatabasePath:    filepath.Join(dir, "data", "dota-recorder.sqlite"),
		DefaultVideoDir: filepath.Join(dir, "video"),
		DryRun:          true,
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
