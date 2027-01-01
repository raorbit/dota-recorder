package gsi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	// HeroDemoMap is the map.name of the default Hero Demo map.
	HeroDemoMap = "hero_demo_main"

	// heroDemoMapPrefix is what every Hero Demo map name starts with. The demo addon ships a map per
	// season (hero_demo_main, hero_demo_frostivus, hero_demo_winter, hero_demo_spring,
	// hero_demo_desert), so one exact name misses the others.
	heroDemoMapPrefix = "hero_demo"

	// UnknownState stands in for an absent map.game_state, so the state machine holds still rather
	// than failing on a frame it doesn't understand.
	UnknownState = "UNKNOWN"
)

// Frame is the normalized view of one GSI sample that the state machine and tagger consume.
//
// WallClockMillis is the local arrival time, for storage and display. MonotonicNanos is the arrival
// stamp the video offsets are computed from, so a clock step can't move a marker. GameClock is
// map.clock_time verbatim, for display only, and may be negative before the horn.
//
// On hero selection and heartbeat pings the hero and player blocks are absent. HeroPresent and
// PlayerPresent report them independently, because a reconnect can drop one and not the other. Alive
// is only true when the hero block exists and reports alive, so a missing hero never reads as a
// phantom death. An absent player block leaves the counters at zero, and the tagger allows for that.
//
// Spectating marks a game the user only watches, live or as a replay. Its hero and player blocks hold
// everyone else's, so both read as absent.
type Frame struct {
	WallClockMillis int64
	MonotonicNanos  int64
	GameState       string
	GameClock       int
	Paused          bool
	HeroPresent     bool
	Alive           bool
	PlayerPresent   bool
	MatchID         int64
	MapName         string
	Hero            string
	HeroID          int
	Activity        string
	Kills           int
	Deaths          int
	Assists         int
	RadiantScore    int
	DireScore       int
	Spectating      bool
}

// IsHeroDemo keys off the map name rather than a zero match id, which a private lobby reports too.
func (f Frame) IsHeroDemo() bool {
	return strings.HasPrefix(f.MapName, heroDemoMapPrefix)
}

// Payload is the raw GSI body. The JSON is large and changes between Dota client versions, so only
// the nested fields the core uses are modeled, and the shape comes from a real captured frame rather
// than from docs. Scalars use the flexible types below because a field changing representation in a
// client update (a number becoming a string, say) shouldn't cost the whole feed.
type Payload struct {
	Map    *mapBlock    `json:"map"`
	Player *playerBlock `json:"player"`
	Hero   *heroBlock   `json:"hero"`
	Auth   *authBlock   `json:"auth"`
}

type mapBlock struct {
	Name         flexString `json:"name"`
	MatchID      flexString `json:"matchid"`
	ClockTime    flexInt    `json:"clock_time"`
	GameState    flexString `json:"game_state"`
	Paused       flexBool   `json:"paused"`
	RadiantScore flexInt    `json:"radiant_score"`
	DireScore    flexInt    `json:"dire_score"`
}

type playerBlock struct {
	AccountID flexString `json:"accountid"`
	Activity  flexString `json:"activity"`
	Kills     flexInt    `json:"kills"`
	Deaths    flexInt    `json:"deaths"`
	Assists   flexInt    `json:"assists"`
	teamBlocks
}

type heroBlock struct {
	ID    flexInt    `json:"id"`
	Name  flexString `json:"name"`
	Alive flexBool   `json:"alive"`
	teamBlocks
}

// teamBlocks is the other shape of the player and hero blocks. To someone playing, Dota sends their own
// fields flat. To someone watching, it nests all ten players by team, 2 for Radiant and 3 for Dire:
// {"team2": {"player0": {...}, ...}, "team3": {"player5": {...}, ...}}.
type teamBlocks struct {
	Team2 teamPlayers `json:"team2"`
	Team3 teamPlayers `json:"team3"`
}

func (b teamBlocks) nested() bool {
	return bool(b.Team2 || b.Team3)
}

// teamPlayers reports a team object with at least one player object in it. Anything else there reads as
// false and never fails the decode: the frame may be a real match's, which has to be recorded whatever
// these keys turn into.
type teamPlayers bool

func (v *teamPlayers) UnmarshalJSON(data []byte) error {
	*v = false
	var players map[string]json.RawMessage
	if json.Unmarshal(data, &players) != nil {
		return nil
	}
	for name, player := range players {
		if strings.HasPrefix(name, "player") && bytes.HasPrefix(player, []byte("{")) {
			*v = true
			return nil
		}
	}
	return nil
}

type authBlock struct {
	Token *flexString `json:"token"`
}

func (p *Payload) authToken() (string, bool) {
	if p.Auth == nil || p.Auth.Token == nil {
		return "", false
	}
	return string(*p.Auth.Token), true
}

// AccountID returns the player's 32-bit Dota account id. Dota reports 0 in Hero Demo and bot games,
// which isn't a real account.
func (p *Payload) AccountID() (int64, bool) {
	if p.Player == nil {
		return 0, false
	}
	raw := strings.TrimSpace(string(p.Player.AccountID))
	if raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || !IsValidAccountID(id) {
		return 0, false
	}
	return id, true
}

// IsValidAccountID reports whether v is a real 32-bit Dota account id, the low half of a SteamID.
func IsValidAccountID(v int64) bool {
	return v > 0 && v <= math.MaxUint32
}

// spectating reports a payload whose blocks are nested by team. A hero of the user's own beside them
// means they are playing after all.
func (p *Payload) spectating() bool {
	if p.Hero != nil && p.Hero.Name != "" {
		return false
	}
	return (p.Player != nil && p.Player.nested()) || (p.Hero != nil && p.Hero.nested())
}

// Frame flattens the payload, stamped with the arrival times the receiver took on entry.
func (p *Payload) Frame(wallClockMillis, monotonicNanos int64) Frame {
	frame := Frame{
		WallClockMillis: wallClockMillis,
		MonotonicNanos:  monotonicNanos,
		GameState:       UnknownState,
		Spectating:      p.spectating(),
	}
	if m := p.Map; m != nil {
		if m.GameState != "" {
			frame.GameState = string(m.GameState)
		}
		frame.GameClock = int(m.ClockTime)
		frame.Paused = bool(m.Paused)
		frame.MatchID = ParseMatchID(string(m.MatchID))
		frame.MapName = string(m.Name)
		frame.RadiantScore = int(m.RadiantScore)
		frame.DireScore = int(m.DireScore)
	}
	if h := p.Hero; h != nil && !frame.Spectating {
		frame.HeroPresent = true
		frame.Alive = bool(h.Alive)
		frame.Hero = string(h.Name)
		frame.HeroID = int(h.ID)
	}
	if player := p.Player; player != nil && !frame.Spectating {
		frame.PlayerPresent = true
		frame.Kills = int(player.Kills)
		frame.Deaths = int(player.Deaths)
		frame.Assists = int(player.Assists)
		frame.Activity = string(player.Activity)
	}
	return frame
}

// ParseMatchID parses map.matchid, which is a string on the wire. Blank or unparseable values are 0:
// a private lobby or Hero Demo really reports "0", and a future client mustn't crash the feed.
func ParseMatchID(raw string) int64 {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// The flex types accept the scalar coercions the 0.1.x JSON parser applied silently. Anything
// structural in a scalar's place, or text that isn't a number where one belongs, fails the decode
// and the frame is dropped, as it was there.

type flexInt int

func (v *flexInt) UnmarshalJSON(data []byte) error {
	text := string(data)
	if text == "null" {
		return nil
	}
	if strings.HasPrefix(text, `"`) {
		unquoted, err := strconv.Unquote(text)
		if err != nil {
			return fmt.Errorf("gsi: bad string %s: %w", text, err)
		}
		if strings.TrimSpace(unquoted) == "" {
			*v = 0
			return nil
		}
		text = strings.TrimSpace(unquoted)
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return fmt.Errorf("gsi: %s is not a number", text)
	}
	*v = flexInt(math.Trunc(number))
	return nil
}

type flexString string

func (v *flexString) UnmarshalJSON(data []byte) error {
	text := string(data)
	switch {
	case text == "null":
		return nil
	case strings.HasPrefix(text, `"`):
		unquoted, err := strconv.Unquote(text)
		if err != nil {
			return fmt.Errorf("gsi: bad string %s: %w", text, err)
		}
		*v = flexString(unquoted)
		return nil
	case strings.HasPrefix(text, "{"), strings.HasPrefix(text, "["):
		return fmt.Errorf("gsi: %s is not a scalar", text)
	default:
		*v = flexString(text) // a number or boolean, as its JSON text
		return nil
	}
}

type flexBool bool

func (v *flexBool) UnmarshalJSON(data []byte) error {
	text := string(data)
	switch text {
	case "null":
		return nil
	case "true":
		*v = true
		return nil
	case "false":
		*v = false
		return nil
	}
	if strings.HasPrefix(text, `"`) {
		unquoted, err := strconv.Unquote(text)
		if err != nil {
			return fmt.Errorf("gsi: bad string %s: %w", text, err)
		}
		switch strings.ToLower(strings.TrimSpace(unquoted)) {
		case "true":
			*v = true
			return nil
		case "false", "":
			*v = false
			return nil
		}
		return fmt.Errorf("gsi: %s is not a boolean", text)
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return fmt.Errorf("gsi: %s is not a boolean", text)
	}
	*v = number != 0
	return nil
}
