package fsm

import (
	"io"
	"log/slog"

	"github.com/raorbit/dota-recorder-go/internal/gsi"
)

const (
	loadingState  = "DOTA_GAMERULES_STATE_WAIT_FOR_PLAYERS_TO_LOAD"
	heroSelection = "DOTA_GAMERULES_STATE_HERO_SELECTION"
	strategyState = "DOTA_GAMERULES_STATE_STRATEGY_TIME"
	preGameState  = "DOTA_GAMERULES_STATE_PRE_GAME"
	inProgress    = "DOTA_GAMERULES_STATE_GAME_IN_PROGRESS"
	postGameState = "DOTA_GAMERULES_STATE_POST_GAME"
)

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// frameBuilder keeps synthetic frames readable: each test varies only what it cares about, and the
// defaults model a normal in-progress frame with a live hero.
type frameBuilder struct{ f gsi.Frame }

func frame() *frameBuilder {
	return &frameBuilder{f: gsi.Frame{
		GameState:     inProgress,
		HeroPresent:   true,
		Alive:         true,
		PlayerPresent: true,
		MapName:       "dota",
		Hero:          "npc_dota_hero_drow_ranger",
		HeroID:        6,
		Activity:      "playing",
	}}
}

func (b *frameBuilder) wall(v int64) *frameBuilder       { b.f.WallClockMillis = v; return b }
func (b *frameBuilder) mono(v int64) *frameBuilder       { b.f.MonotonicNanos = v; return b }
func (b *frameBuilder) state(v string) *frameBuilder     { b.f.GameState = v; return b }
func (b *frameBuilder) clock(v int) *frameBuilder        { b.f.GameClock = v; return b }
func (b *frameBuilder) paused(v bool) *frameBuilder      { b.f.Paused = v; return b }
func (b *frameBuilder) heroPresent(v bool) *frameBuilder { b.f.HeroPresent = v; return b }
func (b *frameBuilder) alive(v bool) *frameBuilder       { b.f.Alive = v; return b }
func (b *frameBuilder) player(v bool) *frameBuilder      { b.f.PlayerPresent = v; return b }
func (b *frameBuilder) matchID(v int64) *frameBuilder    { b.f.MatchID = v; return b }
func (b *frameBuilder) mapName(v string) *frameBuilder   { b.f.MapName = v; return b }
func (b *frameBuilder) hero(v string) *frameBuilder      { b.f.Hero = v; return b }
func (b *frameBuilder) activity(v string) *frameBuilder  { b.f.Activity = v; return b }
func (b *frameBuilder) kills(v int) *frameBuilder        { b.f.Kills = v; return b }
func (b *frameBuilder) deaths(v int) *frameBuilder       { b.f.Deaths = v; return b }
func (b *frameBuilder) assists(v int) *frameBuilder      { b.f.Assists = v; return b }

func (b *frameBuilder) heroDemo() *frameBuilder { return b.heroDemoOn(gsi.HeroDemoMap) }

// heroDemoOn is a Hero Demo frame on one of the demo's seasonal maps, such as hero_demo_frostivus.
func (b *frameBuilder) heroDemoOn(demoMap string) *frameBuilder {
	b.f.MapName = demoMap
	b.f.MatchID = 0
	return b
}

func (b *frameBuilder) noHero() *frameBuilder {
	b.f.HeroPresent = false
	b.f.Alive = false
	b.f.Hero = ""
	return b
}

func (b *frameBuilder) noPlayer() *frameBuilder {
	b.f.PlayerPresent = false
	b.f.Kills = 0
	b.f.Deaths = 0
	b.f.Assists = 0
	return b
}

// spectating is a frame of a game the user only watches, whose blocks are everyone else's.
func (b *frameBuilder) spectating() *frameBuilder {
	b.f.Spectating = true
	return b.noHero().noPlayer().activity("")
}

func (b *frameBuilder) build() gsi.Frame { return b.f }

func playingFrame() gsi.Frame  { return frame().state(inProgress).activity("playing").build() }
func postGameFrame() gsi.Frame { return frame().state(postGameState).noHero().build() }
