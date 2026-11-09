// Package clock bundles the two clocks the record path reads, so a test can pin either one.
package clock

import "time"

// Source is a monotonic clock and a wall clock. The monotonic one anchors every video offset and
// the finalize duration, so an NTP step during a match can't move a marker. The wall clock is for
// storage and display only (played_at, created_at, the journal, pause spans) and never for offset
// math.
type Source struct {
	nanos      func() int64
	wallMillis func() int64
}

// System returns the real clocks. The monotonic one counts from this call, and all that's ever done
// with it is subtraction.
func System() Source {
	start := time.Now()
	return Source{
		nanos:      func() int64 { return int64(time.Since(start)) },
		wallMillis: func() int64 { return time.Now().UnixMilli() },
	}
}

// New returns a Source over the given clocks, for tests.
func New(nanos, wallMillis func() int64) Source {
	return Source{nanos: nanos, wallMillis: wallMillis}
}

// Nanos reads the monotonic clock.
func (s Source) Nanos() int64 {
	return s.nanos()
}

// WallMillis reads the wall clock, in milliseconds since the epoch.
func (s Source) WallMillis() int64 {
	return s.wallMillis()
}
