package retention

import "sync/atomic"

// LowDisk is one low-disk observation. ObservedAtMs is the wall-clock time of the check that saw it,
// so a consumer notifies on a new observation and not on every poll that still sees the same one.
type LowDisk struct {
	FreeBytes      int64
	ThresholdBytes int64
	Message        string
	ObservedAtMs   int64
}

// LowDiskState keeps the latest low-disk observation, so the status snapshot can carry it to a window
// opened after the hourly check's one-off frame went out. The zero value is ready to use, and it is
// safe to read from any goroutine.
type LowDiskState struct {
	current atomic.Pointer[LowDisk]
}

// Set records the observation of the latest check that found the drive low.
func (s *LowDiskState) Set(observation LowDisk) {
	s.current.Store(&observation)
}

// Clear records that the latest check found the drive healthy.
func (s *LowDiskState) Clear() {
	s.current.Store(nil)
}

// Current returns a copy of the current observation, or nil while the drive is healthy or unchecked.
func (s *LowDiskState) Current() *LowDisk {
	observation := s.current.Load()
	if observation == nil {
		return nil
	}
	copied := *observation
	return &copied
}
