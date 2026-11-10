package clip

import (
	"math"
	"slices"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// DefaultRampageThreshold is the fewest kills that count as a rampage.
	DefaultRampageThreshold = 5
	// DefaultRampageMaxGapSeconds is the widest gap between two kills that keeps them in one chain.
	DefaultRampageMaxGapSeconds = 18.0
)

// RampageSpan is one rampage: a run of kills in video-offset seconds, the base markers use, so a span
// can go straight to the seeker or the clipper.
type RampageSpan struct {
	FirstOffsetS float64
	LastOffsetS  float64
	KillCount    int
}

// DetectRampages finds rampages among kill offsets with the default 5 kills and 18 seconds.
func DetectRampages(killOffsetsS []float64) []RampageSpan {
	return DetectRampagesWith(killOffsetsS, DefaultRampageThreshold, DefaultRampageMaxGapSeconds)
}

// DetectRampagesWith finds every chain of at least threshold kills in which each kill lands within
// maxGapSeconds of the one before. Order doesn't matter. Kills at the same offset are separate kills,
// since a double kill lands on one tick. A long streak is one span from its first kill to its last.
func DetectRampagesWith(killOffsetsS []float64, threshold int, maxGapSeconds float64) []RampageSpan {
	sorted := make([]float64, 0, len(killOffsetsS))
	for _, offset := range killOffsetsS {
		// NaN would break the sort. It stands in for the null the 0.1.x list could hold.
		if !math.IsNaN(offset) {
			sorted = append(sorted, offset)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	slices.Sort(sorted)

	var spans []RampageSpan
	first, prev, count := sorted[0], sorted[0], 1
	for _, offset := range sorted[1:] {
		if offset-prev <= maxGapSeconds {
			count++
		} else {
			if count >= threshold {
				spans = append(spans, RampageSpan{first, prev, count})
			}
			first, count = offset, 1
		}
		prev = offset
	}
	if count >= threshold {
		spans = append(spans, RampageSpan{first, prev, count})
	}
	return spans
}

// DetectRampagesInMarkers is DetectRampages over a match's markers, of which only kills count.
func DetectRampagesInMarkers(markers []store.Marker) []RampageSpan {
	var kills []float64
	for _, marker := range markers {
		if marker.Type == "kill" {
			kills = append(kills, marker.VideoOffsetS)
		}
	}
	return DetectRampages(kills)
}
