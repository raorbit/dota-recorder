package enrich

import "testing"

// A match on a hero the table lacks waits for an app update, and without an account id in OpenDota's
// answer it never gets a result.
func TestHeroMapKnowsTheNewestHeroes(t *testing.T) {
	heroes := loadHeroMap()
	for id, want := range map[int]string{145: "kez", 150: "bex", 155: "largo"} {
		if got := heroes.slugForID(&id); got != want {
			t.Errorf("hero %d: got %q, want %q", id, got, want)
		}
	}
}
