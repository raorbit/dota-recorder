package enrich

import (
	_ "embed"
	"strconv"
	"strings"
)

const heroNamePrefix = "npc_dota_hero_"

// heroIDsFile maps OpenDota hero ids to Dota's internal hero names, the fallback join when OpenDota
// hides a player's account id. Refresh it when Valve ships a hero.
//
//go:embed hero-ids.properties
var heroIDsFile string

// heroMap is the parsed hero table. It's built once per Enricher, so the package holds no state.
type heroMap struct {
	namesByID  map[int]string
	knownSlugs map[string]bool
}

func loadHeroMap() heroMap {
	m := heroMap{namesByID: map[int]string{}, knownSlugs: map[string]bool{}}
	for _, line := range strings.Split(heroIDsFile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		id, err := strconv.Atoi(strings.TrimSpace(key))
		if err != nil {
			continue
		}
		name := strings.TrimSpace(value)
		m.namesByID[id] = name
		m.knownSlugs[heroSlug(name)] = true
	}
	return m
}

// slugForID returns the bare slug for an OpenDota hero id, or blank when the table can't name it.
func (m heroMap) slugForID(id *int) string {
	if id == nil {
		return ""
	}
	return heroSlug(m.namesByID[*id])
}

// heroSlug strips the npc_dota_hero_ prefix, so either side of the join may already be a bare slug.
func heroSlug(name string) string {
	return strings.TrimPrefix(name, heroNamePrefix)
}
