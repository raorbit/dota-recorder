package clip

import (
	"reflect"
	"testing"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

func wantSpans(t *testing.T, got []RampageSpan, want ...RampageSpan) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("spans = %+v, want %+v", got, want)
	}
}

func TestNoKillsMakeNoRampage(t *testing.T) {
	wantSpans(t, DetectRampages(nil))
}

func TestFourKillsAreOneShortOfARampage(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{10, 20, 30, 40}))
}

func TestFiveKillsInsideTheWindowAreOneRampage(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{100, 110, 120, 130, 140}), RampageSpan{100, 140, 5})
}

func TestOneGapOverTheWindowSplitsTheStreak(t *testing.T) {
	// Chains of three and two, neither enough.
	wantSpans(t, DetectRampages([]float64{10, 20, 30, 50, 60}))
}

func TestALongStreakIsOneSpanFromFirstToLast(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{0, 5, 10, 15, 20, 25}), RampageSpan{0, 25, 6})
}

func TestAGapOfExactlyTheWindowKeepsTheChain(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{0, 18, 36, 54, 72}), RampageSpan{0, 72, 5})
}

func TestTwoStreaksInOneMatchAreTwoRampages(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{10, 20, 30, 40, 50, 200, 210, 220, 230, 240}),
		RampageSpan{10, 50, 5}, RampageSpan{200, 240, 5})
}

func TestKillsAtTheSameOffsetCountSeparately(t *testing.T) {
	// A double kill lands on one tick and is still two kills.
	wantSpans(t, DetectRampages([]float64{10, 20, 20, 30, 40}), RampageSpan{10, 40, 5})
}

func TestUnsortedKillsAreSortedFirst(t *testing.T) {
	wantSpans(t, DetectRampages([]float64{130, 100, 140, 110, 120}), RampageSpan{100, 140, 5})
}

func TestACustomThresholdAndGapAreHonoured(t *testing.T) {
	wantSpans(t, DetectRampagesWith([]float64{0, 4, 8, 38}, 3, 5), RampageSpan{0, 8, 3})
}

func marker(kind string, offset float64) store.Marker {
	return store.Marker{Type: kind, VideoOffsetS: offset, Source: "gsi"}
}

func TestOnlyKillMarkersCountTowardARampage(t *testing.T) {
	markers := []store.Marker{
		marker("death", 5), marker("kill", 10), marker("assist", 12), marker("kill", 20),
		marker("kill", 30), marker("death", 35), marker("kill", 40), marker("kill", 50),
	}
	wantSpans(t, DetectRampagesInMarkers(markers), RampageSpan{10, 50, 5})
}

func TestMarkersWithoutKillsMakeNoRampage(t *testing.T) {
	markers := []store.Marker{marker("death", 5), marker("assist", 12), marker("roshan", 300)}
	wantSpans(t, DetectRampagesInMarkers(markers))
}
