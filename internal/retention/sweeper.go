// Package retention keeps recordings inside the user's disk budgets. The sweeper deletes
// unstarred recordings, then clips, while stored video is over the sum of every drive's cap, and warns
// when the video drive runs low. Event games go first, then losses, then the oldest, and the last
// week's recordings only after all of those. The archiver
// moves the oldest recordings off the active drive onto the archive drives when the active drive alone
// is over its cap. Both run under the storage maintenance lock shared with everything else that moves
// or deletes recordings.
package retention

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/clock"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	bytesPerGB = 1024 * 1024 * 1024

	// defaultCapGB stands in for an unset or non-positive cap, matching the settings default.
	defaultCapGB = 50

	// lowDiskThresholdBytes is about one long match's worth of recording.
	lowDiskThresholdBytes = 5 * bytesPerGB

	// missConfirmationMinAgeMS is how old a first missing-file observation must be before its row is
	// reconciled. A later pass alone is no time guarantee: every archiver pass, two minutes apart, runs
	// a sweep, which is mid-way through a starred recording being cut and pasted to a slow USB drive.
	missConfirmationMinAgeMS = 30 * 60 * 1000

	// recentMatchMS is how long a recording is kept out of the event and loss order: until it's this
	// old it is evicted only once every older unstarred recording is gone.
	recentMatchMS = 7 * 24 * 60 * 60 * 1000

	sweepInitialDelay = time.Minute
	sweepInterval     = time.Hour
)

// Store is the part of the database retention reads and writes. *store.Store satisfies it.
type Store interface {
	FindAllMatches(ctx context.Context) ([]store.Match, error)
	FindAllClips(ctx context.Context) ([]store.Clip, error)
	FindMatchSweepCandidates(ctx context.Context, recentSinceMs int64) ([]store.Match, error)
	FindClipSweepCandidates(ctx context.Context) ([]store.Clip, error)
	ClaimMatchForSweep(ctx context.Context, id int64, videoPath string) (bool, error)
	PruneSweptMatch(ctx context.Context, id int64, videoPath string) (bool, error)
	ReconcileMissingMatchVideo(ctx context.Context, id int64, videoPath string) (int64, error)
	ClaimClipForSweep(ctx context.Context, id int64, videoPath string) (bool, error)
	DeleteClip(ctx context.Context, id int64) error
	UpdateVideoPath(ctx context.Context, id int64, videoPath, thumbPath string) (int64, error)
	UpdateClipVideoPath(ctx context.Context, id int64, videoPath, thumbPath string) error
}

// Publisher sends an event to the open windows. The bridge's Hub has exactly this method.
type Publisher interface {
	Publish(kind string, payload any)
}

type noPublisher struct{}

func (noPublisher) Publish(string, any) {}

// SweeperOptions wires a Sweeper.
type SweeperOptions struct {
	Store     Store // the app passes its *store.Store
	Settings  *settings.Store
	Lock      sync.Locker   // the storage maintenance lock; not reentrant
	Publisher Publisher     // optional
	LowDisk   *LowDiskState // optional; one is made when nil
	Clock     clock.Source
	Logger    *slog.Logger
	// DiskSpace reports a folder's free and total bytes. Defaults to procs.DiskSpace.
	DiskSpace func(path string) (free, total uint64, err error)
	// FileSize reports a file's size on disk. Defaults to os.Stat.
	FileSize func(path string) (int64, error)
	// AdoptedRowsHeldBefore is boot recovery's hold while its one-time release of the rows adopted
	// before the adoption floors is still owed (fsm.Recovery.AdoptedRowsHeldBefore): an unstarred
	// gsi_only row created before the time it returns may be the user's own OBS recording, so no pass
	// deletes or moves it. Like a starred row it still counts against the budget. Nil holds nothing.
	AdoptedRowsHeldBefore func() int64
}

// Sweeper enforces the global disk budget. Eviction order spans every drive, never per drive:
// the per-drive caps only decide where the archiver puts files.
type Sweeper struct {
	store     Store
	settings  *settings.Store
	lock      sync.Locker
	publisher Publisher
	lowDisk   *LowDiskState
	clock     clock.Source
	log       *slog.Logger
	diskSpace func(string) (uint64, uint64, error)
	fileSize  func(string) (int64, error)
	// heldBefore is AdoptedRowsHeldBefore. Recovery changes the hold only under lock, so a pass reads
	// it once.
	heldBefore func() int64

	// firstMiss maps a row and the path it pointed at to when its file was first seen missing. Only a
	// miss that lasts into a later pass, at least missConfirmationMinAgeMS later, may change the row.
	// It's in memory on purpose: a restart only restarts the wait. Guarded by lock, as is sweepPass,
	// which ticks on every sweep including the archiver's.
	firstMiss map[string]firstMiss
	sweepPass int64

	// drives is the evidence about storage folders at a drive's root, taken afresh by each pass's
	// measurement under lock. isVolumeRoot is isVolumeRoot, a seam for the tests.
	drives       *libraryDrives
	isVolumeRoot func(string) bool
}

type firstMiss struct {
	pass     int64
	atMillis int64
}

// SweepResult is the outcome of a sweep. TotalAfterBytes and CapBytes are the budget it ended with.
type SweepResult struct {
	FreedBytes      int64
	DeletedIDs      []int64
	TotalAfterBytes int64
	CapBytes        int64
}

// NewSweeper returns a Sweeper.
func NewSweeper(opts SweeperOptions) *Sweeper {
	s := &Sweeper{
		store:      opts.Store,
		settings:   opts.Settings,
		lock:       opts.Lock,
		publisher:  opts.Publisher,
		lowDisk:    opts.LowDisk,
		clock:      opts.Clock,
		log:        opts.Logger,
		diskSpace:  opts.DiskSpace,
		fileSize:   opts.FileSize,
		heldBefore: opts.AdoptedRowsHeldBefore,
		firstMiss:  map[string]firstMiss{},
	}
	s.isVolumeRoot = isVolumeRoot
	if s.publisher == nil {
		s.publisher = noPublisher{}
	}
	if s.lowDisk == nil {
		s.lowDisk = &LowDiskState{}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.diskSpace == nil {
		s.diskSpace = procs.DiskSpace
	}
	if s.fileSize == nil {
		s.fileSize = statSize
	}
	if s.heldBefore == nil {
		s.heldBefore = func() int64 { return math.MinInt64 }
	}
	return s
}

// LowDisk returns the state the free-space check records into, for the status snapshot.
func (s *Sweeper) LowDisk() *LowDiskState {
	return s.lowDisk
}

// Run sweeps a minute after it starts and then an hour after each pass ends, until ctx is cancelled.
// The delay keeps the first pass clear of startup.
func (s *Sweeper) Run(ctx context.Context) {
	runEvery(ctx, s.log, sweepInitialDelay, sweepInterval, s.Pass)
}

// Pass is one scheduled pass: a sweep, then the free-space check, so the check sees the disk after
// eviction. A failed sweep doesn't skip the check.
func (s *Sweeper) Pass(ctx context.Context) {
	if _, err := s.Sweep(ctx); err != nil {
		s.log.Error("retention: sweep failed", "err", err)
	}
	s.CheckFreeSpace(ctx)
}

// Sweep runs one retention pass with no recording protected.
func (s *Sweeper) Sweep(ctx context.Context) (SweepResult, error) {
	return s.SweepProtecting(ctx, 0)
}

// SweepProtecting runs one retention pass that never evicts match protectedID, even when it's the
// oldest. Zero protects nothing. Nor does it evict a row boot recovery holds (AdoptedRowsHeldBefore).
//
// While stored video is over the budget it deletes unstarred recordings' files and nulls their
// paths, keeping the rows, in FindMatchSweepCandidates' order: event games before the rest, losses
// first in each, oldest first within that, and the last week's after all of them. Then it deletes the oldest unstarred clips, files and rows.
// A file gone from a reachable drive counts as zero bytes from its first miss, but its row waits for a
// later, aged miss. When any reachable file can't be measured the pass evicts nothing.
func (s *Sweeper) SweepProtecting(ctx context.Context, protectedID int64) (SweepResult, error) {
	// The archiver mutates the same files and rows from its own goroutine.
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.sweepLocked(ctx, protectedID)
}

func (s *Sweeper) sweepLocked(ctx context.Context, protectedID int64) (SweepResult, error) {
	s.sweepPass++
	// One reading for the whole pass. An archive drive added back in between would otherwise have its
	// recordings counted against a budget without its cap, and every one over that deleted.
	current := s.settings.Get()
	capBytes := s.capBytes(current)
	stored, err := s.measureStoredBytes(ctx, current)
	if err != nil {
		return SweepResult{}, err
	}
	total := stored.total
	if total <= capBytes {
		return emptyResult(total, capBytes), nil
	}
	if stored.ambiguous {
		// Evicting real recordings against a guessed size is worse than sweeping an hour late.
		s.log.Warn("retention: sweep skipped this cycle, the stored-bytes measurement was ambiguous",
			"measured_bytes", total, "cap_bytes", capBytes)
		return emptyResult(total, capBytes), nil
	}

	candidates, err := s.store.FindMatchSweepCandidates(ctx, s.clock.WallMillis()-recentMatchMS)
	if err != nil {
		return SweepResult{}, err
	}
	heldBefore := s.heldBefore()
	deletedIDs := []int64{}
	var freed int64
	for _, m := range candidates {
		if total <= capBytes {
			break
		}
		if protectedID != 0 && m.ID == protectedID {
			continue
		}
		if m.AdoptedBefore(heldBefore) {
			continue // maybe the user's own file, which the release would leave where it is
		}
		if s.unmanaged(current, m.VideoPath) {
			// An unplugged drive, where deleting would see the path as already gone and orphan an
			// intact recording, a read-only folder or a removed archive drive. Either way its bytes are
			// out of the budget.
			continue
		}
		freedBytes, ok, err := s.evictMatch(ctx, m, stored, &total)
		if err != nil {
			// A failed claim changed nothing and retries next sweep.
			s.log.Warn("retention: could not evict a recording", "match", m.ID, "err", err)
			continue
		}
		if ok {
			deletedIDs = append(deletedIDs, m.ID)
			freed += freedBytes
		}
	}

	// Clips last, only once every unstarred recording is gone. A clip's row is worth nothing without
	// its file, so both go.
	clipCandidates, err := s.store.FindClipSweepCandidates(ctx)
	if err != nil {
		return SweepResult{}, err
	}
	clipsDeleted := 0
	for _, clip := range clipCandidates {
		if total <= capBytes {
			break
		}
		if s.unmanaged(current, clip.VideoPath) {
			continue
		}
		freedBytes, ok, err := s.evictClip(ctx, clip, stored, &total)
		if err != nil {
			// The claim changes nothing, so the row is as the pass found it.
			s.log.Warn("retention: could not evict a clip", "clip", clip.ID, "err", err)
			continue
		}
		if ok {
			freed += freedBytes
			clipsDeleted++
		}
	}

	if len(deletedIDs) > 0 || clipsDeleted > 0 {
		s.publisher.Publish("retention.swept", map[string]any{
			"freedBytes": freed,
			"deletedIds": deletedIDs,
		})
		s.log.Info("retention: sweep freed space", "freed_bytes", freed, "recordings", len(deletedIDs),
			"clips", clipsDeleted, "cap_bytes", capBytes)
	}
	return SweepResult{FreedBytes: freed, DeletedIDs: deletedIDs, TotalAfterBytes: total, CapBytes: capBytes}, nil
}

// evictMatch deletes one candidate recording's files and reports the bytes freed and whether it did.
func (s *Sweeper) evictMatch(ctx context.Context, m store.Match, stored storedBytes, total *int64) (int64, bool, error) {
	stat := s.statFileBytes(m.VideoPath, m.FileSizeBytes)
	if stat.ambiguous {
		s.log.Warn("retention: sweep skipped a recording it could not stat", "match", m.ID, "path", m.VideoPath)
		return 0, false, nil
	}
	if stat.missing {
		// Gone since the measurement. Refund what it counted, or the pass would evict others to offset
		// bytes that are already gone.
		*total -= stored.counted[missKey("match", m.ID, m.VideoPath)]
		s.reconcileMissingMatchVideo(ctx, m)
		return 0, false, nil
	}
	// The claim re-checks the star, and that the row still points at this video, in one UPDATE that
	// changes nothing, because a star commits outside the maintenance lock. Only a claimed row has its
	// video unlinked, and the row is pruned only once the video is gone, with nothing held across the
	// unlink, which can wait seconds on an archive drive. So a failed unlink leaves the row as it was,
	// pointing at its intact file for the next sweep, and a process ended part way never leaves a
	// pruned row over a file still on disk, which nothing would count or sweep again. One ended after
	// the unlink leaves a row pointing at a missing file, which the missing-file check catches up.
	claimed, err := s.store.ClaimMatchForSweep(ctx, m.ID, m.VideoPath)
	if err != nil {
		return 0, false, err
	}
	if !claimed {
		return 0, false, nil
	}
	if !s.deleteFileQuietly(m.VideoPath) {
		// The thumbnail is untouched too, so the row's thumbnail path still holds.
		s.log.Warn("retention: sweep left a recording intact because its video could not be deleted", "match", m.ID)
		return 0, false, nil
	}
	// The bytes are gone whatever happens to the prune. Not crediting them would have the pass evict
	// newer recordings to offset them, every one of them while no prune can land.
	*total -= stat.bytes
	pruned, err := s.store.PruneSweptMatch(ctx, m.ID, m.VideoPath)
	if err != nil {
		// The row keeps pointing at the deleted video until the missing-file check catches it up, and
		// the thumbnail goes with its video as it would have.
		s.log.Warn("retention: sweep deleted a recording's video but could not prune its row", "match", m.ID, "err", err)
		s.deleteFileQuietly(m.ThumbPath)
		return 0, false, nil
	}
	if !pruned {
		// Repointed during the unlink, so the row's thumbnail may be this one still, and it is kept.
		s.log.Warn("retention: sweep deleted a recording's video but its row had moved on, leaving the row as it is", "match", m.ID)
		return 0, false, nil
	}
	if !s.deleteFileQuietly(m.ThumbPath) {
		s.log.Warn("retention: sweep could not delete a recording's thumbnail, pruned its row anyway", "match", m.ID)
	}
	return stat.bytes, true, nil
}

// evictClip deletes one candidate clip, file before row, and reports the bytes freed and whether it did.
func (s *Sweeper) evictClip(ctx context.Context, clip store.Clip, stored storedBytes, total *int64) (int64, bool, error) {
	key := missKey("clip", clip.ID, clip.VideoPath)
	stat := s.statFileBytes(clip.VideoPath, clip.FileSizeBytes)
	if stat.ambiguous {
		s.log.Warn("retention: sweep skipped a clip it could not stat", "clip", clip.ID, "path", clip.VideoPath)
		return 0, false, nil
	}
	if stat.missing {
		*total -= stored.counted[key]
		s.dropMissingClip(ctx, clip)
		return 0, false, nil
	}
	claimed, err := s.store.ClaimClipForSweep(ctx, clip.ID, clip.VideoPath)
	if err != nil {
		return 0, false, err
	}
	if !claimed {
		return 0, false, nil
	}
	// The file goes first. Were the row deleted first and the unlink then failed, nothing would
	// reference the file again: the orphan scan never looks inside the clips folder.
	videoGone := s.deleteFileQuietly(clip.VideoPath)
	thumbGone := s.deleteFileQuietly(clip.ThumbPath)
	if !videoGone {
		s.log.Warn("retention: sweep left a clip intact because its video could not be deleted", "clip", clip.ID)
		return 0, false, nil
	}
	if !thumbGone {
		s.log.Warn("retention: sweep could not delete a clip's thumbnail, deleting its row anyway", "clip", clip.ID)
	}
	if err := s.store.DeleteClip(ctx, clip.ID); err != nil {
		// The file is gone, so its bytes are credited, or one more clip would be evicted to offset
		// them. The row keeps its dangling path and a later sweep's miss flow drops it.
		*total -= stored.counted[key]
		s.log.Warn("retention: sweep could not delete a clip row", "clip", clip.ID, "err", err)
		return 0, false, nil
	}
	*total -= stat.bytes
	return stat.bytes, true, nil
}

// CheckFreeSpace warns when the video drive has less than the low-disk threshold free: it records the
// observation, publishes an error frame scoped to the disk and returns the warning. A healthy check
// clears the state and returns "", and a failed probe leaves it as it was. It never blocks recording.
// Nor does it make room: a sweep goes by the caps alone, and a library within them stays as it is
// however full the drive gets. So the warning says what the user can do.
func (s *Sweeper) CheckFreeSpace(context.Context) string {
	videoDir := s.settings.Get().VideoDir
	if strings.TrimSpace(videoDir) == "" {
		videoDir = "."
	}
	freeSpace, _, err := s.diskSpace(videoDir)
	if err != nil {
		s.log.Debug("retention: free-space check skipped", "dir", videoDir, "err", err)
		return ""
	}
	free := int64(freeSpace)
	if free >= lowDiskThresholdBytes {
		s.lowDisk.Clear()
		return ""
	}
	warning := "Low disk space: " + strconv.FormatInt(free, 10) + " bytes free on the video drive (under " +
		strconv.FormatInt(lowDiskThresholdBytes, 10) + " bytes). Recording stops when the drive is full. Lower Max storage or delete recordings."
	s.lowDisk.Set(LowDisk{
		FreeBytes:      free,
		ThresholdBytes: lowDiskThresholdBytes,
		Message:        warning,
		ObservedAtMs:   s.clock.WallMillis(),
	})
	s.publisher.Publish("error", map[string]any{
		"scope":          "disk",
		"freeBytes":      free,
		"thresholdBytes": int64(lowDiskThresholdBytes),
		"message":        warning,
	})
	s.log.Warn("retention: " + warning)
	return warning
}

// capBytes is the global budget: the active drive's cap plus every archive drive's. Each is clamped
// to the drive's real size, or a cap bigger than the disk would put the budget out of reach and turn
// eviction off. The sum saturates, because one that wrapped negative would put every recording over
// budget.
func (s *Sweeper) capBytes(current *settings.Settings) int64 {
	activeCapGB := current.RetentionCapGB
	if activeCapGB <= 0 {
		activeCapGB = defaultCapGB
	}
	sum := s.clampedCapBytes(current.VideoDir, activeCapGB, true)
	for _, location := range current.StorageLocations {
		if location.CapGB > 0 {
			sum = addSaturating(sum, s.clampedCapBytes(location.Path, location.CapGB, false))
		}
	}
	return sum
}

// addSaturating adds two budgets that are never negative, stopping at math.MaxInt64.
func addSaturating(a, b int64) int64 {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// clampedCapBytes is one drive's budget, clamped to its size. A drive that can't be measured adds its
// raw cap when it's the active one, so a video folder not yet created can't collapse the budget, and
// nothing when it's an archive, so an unplugged one can't offer headroom that doesn't exist.
func (s *Sweeper) clampedCapBytes(dir string, capGB int, active bool) int64 {
	capBytes := settings.CapBytes(capGB)
	var unmeasured int64
	if active {
		unmeasured = capBytes
	}
	if !parsablePath(dir) {
		return unmeasured
	}
	_, total, err := s.diskSpace(dir)
	if err != nil {
		s.log.Debug("retention: total-space probe failed", "dir", dir, "active", active,
			"contributing_bytes", unmeasured, "err", err)
		return unmeasured
	}
	return min(capBytes, int64(total))
}

type storedBytes struct {
	total     int64
	ambiguous bool
	counted   map[string]int64 // per row key, so a candidate that vanishes can be refunded
}

// measureStoredBytes adds up every reachable recording and clip at its real size, the same measure the
// eviction loops subtract. A file confirmed gone counts zero. A file on an unplugged drive is left out
// entirely, as its drive's cap is.
func (s *Sweeper) measureStoredBytes(ctx context.Context, current *settings.Settings) (storedBytes, error) {
	out := storedBytes{counted: map[string]int64{}}
	live := map[string]struct{}{}
	matches, err := s.store.FindAllMatches(ctx)
	if err != nil {
		return storedBytes{}, err
	}
	clips, err := s.store.FindAllClips(ctx)
	if err != nil {
		return storedBytes{}, err
	}
	// Every row goes in, read-only folders' too: a file there is as good evidence as any of which drive
	// holds a letter.
	s.drives = newLibraryDrives(s.isVolumeRoot, matches, clips)
	for _, m := range matches {
		if strings.TrimSpace(m.VideoPath) == "" {
			continue
		}
		key := missKey("match", m.ID, m.VideoPath)
		live[key] = struct{}{}
		// An offline drive is neither presence nor a miss, so its entry is left alone. Neither is a
		// read-only folder or a removed archive drive: a file missing there is someone else's business.
		if s.unmanaged(current, m.VideoPath) {
			continue
		}
		stat := s.statFileBytes(m.VideoPath, m.FileSizeBytes)
		if stat.missing {
			s.reconcileMissingMatchVideo(ctx, m)
			continue
		}
		if !stat.ambiguous {
			delete(s.firstMiss, key) // seen again: the wait starts over
		}
		out.ambiguous = out.ambiguous || stat.ambiguous
		out.total += stat.bytes
		out.counted[key] = stat.bytes
	}
	for _, clip := range clips {
		if strings.TrimSpace(clip.VideoPath) == "" {
			continue
		}
		key := missKey("clip", clip.ID, clip.VideoPath)
		live[key] = struct{}{}
		if s.unmanaged(current, clip.VideoPath) {
			continue
		}
		stat := s.statFileBytes(clip.VideoPath, clip.FileSizeBytes)
		if stat.missing {
			s.dropMissingClip(ctx, clip)
			continue
		}
		if !stat.ambiguous {
			delete(s.firstMiss, key)
		}
		out.ambiguous = out.ambiguous || stat.ambiguous
		out.total += stat.bytes
		out.counted[key] = stat.bytes
	}
	// A key whose row no longer carries that path must not pre-arm some future miss.
	for key := range s.firstMiss {
		if _, ok := live[key]; !ok {
			delete(s.firstMiss, key)
		}
	}
	return out, nil
}

// reconcileMissingMatchVideo catches a row up once its file's miss is confirmed: kept, paths and size
// nulled. Starred rows too, or their stale size would sit out of the budget forever.
func (s *Sweeper) reconcileMissingMatchVideo(ctx context.Context, m store.Match) {
	if !s.missConfirmedAcrossSweeps(missKey("match", m.ID, m.VideoPath)) {
		s.log.Warn("retention: a recording looks gone from a reachable drive, waiting for a later sweep to confirm before changing its row",
			"match", m.ID, "path", m.VideoPath)
		return
	}
	if _, err := s.store.ReconcileMissingMatchVideo(ctx, m.ID, m.VideoPath); err != nil {
		s.log.Warn("retention: could not reconcile a missing recording", "match", m.ID, "err", err)
		return
	}
	s.log.Warn("retention: a recording is gone from a reachable drive, its row is reconciled with the paths nulled",
		"match", m.ID, "path", m.VideoPath)
}

// dropMissingClip deletes a clip's row once its file's miss is confirmed.
func (s *Sweeper) dropMissingClip(ctx context.Context, clip store.Clip) {
	if !s.missConfirmedAcrossSweeps(missKey("clip", clip.ID, clip.VideoPath)) {
		s.log.Warn("retention: a clip looks gone from a reachable drive, waiting for a later sweep to confirm before dropping its row",
			"clip", clip.ID, "path", clip.VideoPath)
		return
	}
	if err := s.store.DeleteClip(ctx, clip.ID); err != nil {
		s.log.Warn("retention: could not drop a missing clip", "clip", clip.ID, "err", err)
		return
	}
	s.log.Warn("retention: a clip is gone from a reachable drive, its row is dropped", "clip", clip.ID, "path", clip.VideoPath)
}

// missConfirmedAcrossSweeps records a miss and reports whether it's confirmed: first seen on an
// earlier pass, at least missConfirmationMinAgeMS ago. A file a user moves out and back must keep its
// row, because a nulled row can never re-link the file and the next boot would adopt it as a new,
// unstarred recording at the front of the eviction queue.
func (s *Sweeper) missConfirmedAcrossSweeps(key string) bool {
	now := s.clock.WallMillis()
	first, seen := s.firstMiss[key]
	if !seen {
		s.firstMiss[key] = firstMiss{pass: s.sweepPass, atMillis: now}
		return false
	}
	if first.pass >= s.sweepPass || now-first.atMillis < missConfirmationMinAgeMS {
		return false
	}
	delete(s.firstMiss, key)
	return true
}

// missKey names a row and its path; the path makes a repointed row a new key.
func missKey(kind string, id int64, path string) string {
	return kind + ":" + strconv.FormatInt(id, 10) + "|" + path
}

type fileStat struct {
	bytes     int64
	missing   bool // the drive is there but the file is gone
	ambiguous bool // the stat failed otherwise, so bytes is only the row's size
}

// statFileBytes measures one stored file. Not-found with its folder present means the file is gone,
// though for a folder at a drive's root only once libraryDrives shows the drive is the library's.
// Any other failure is ambiguous: the row's size is returned for the total, but flagged so nothing is
// deleted against it.
func (s *Sweeper) statFileBytes(path string, dbSize *int64) fileStat {
	if strings.TrimSpace(path) == "" {
		return fileStat{}
	}
	var fallback int64
	if dbSize != nil {
		fallback = *dbSize
	}
	if !parsablePath(path) {
		s.log.Warn("retention: could not stat a file during the sweep", "path", path, "err", "unparsable path")
		return fileStat{bytes: fallback, ambiguous: true}
	}
	size, err := s.fileSize(path)
	if err == nil {
		return fileStat{bytes: size}
	}
	if errors.Is(err, fs.ErrNotExist) {
		if s.drives.reachable(path) {
			return fileStat{missing: true}
		}
		return fileStat{bytes: fallback, ambiguous: true}
	}
	s.log.Warn("retention: could not stat a file during the sweep", "path", path, "err", err)
	return fileStat{bytes: fallback, ambiguous: true}
}

// unmanaged reports that a file is outside what a pass may count or touch: its drive isn't answering,
// it sits in a read-only folder, where it is another app's to keep or delete, or on an archive drive the
// user removed, or it lies outside every storage root. Counting one of those would only make the pass
// evict everything else it can reach while chasing bytes it is not allowed to free.
func (s *Sweeper) unmanaged(current *settings.Settings, path string) bool {
	return !current.IsManaged(path) || !s.drives.reachable(path)
}

// deleteFileQuietly reports whether path is gone afterwards. A blank path counts as gone. A file
// outside every storage root is refused and reported as still there, so its row stays visible. So is
// a file the unlink failed on.
func (s *Sweeper) deleteFileQuietly(path string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	if !parsablePath(path) {
		s.log.Warn("retention: could not delete an unparsable path during the sweep", "path", path)
		return false
	}
	current := s.settings.Get()
	if !settings.IsUnder(path, current.Roots()) {
		s.log.Warn("retention: refusing to delete a file outside all storage roots", "path", path)
		return false
	}
	if current.IsReadOnly(path) {
		s.log.Warn("retention: refusing to delete a file in a read-only folder", "path", path)
		return false
	}
	if !current.IsManaged(path) {
		s.log.Warn("retention: refusing to delete a file on a removed archive drive", "path", path)
		return false
	}
	if err := os.Remove(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			// A locked file must not abort the sweep, and its row keeps the path so the next one retries.
			s.log.Warn("retention: could not delete a file during the sweep", "path", path, "err", err)
			return false
		}
	} else {
		s.log.Debug("retention: deleted", "path", path)
	}
	// Once the unlink has succeeded the file is gone unless a stat proves it's still there, as 0.1.x's
	// !Files.exists read it. A delete stays pending while another handle has the file open, an
	// antivirus scan or a thumbnail handler, and on a volume without POSIX deletes, such as exFAT, the
	// file fails to stat with access denied until that handle closes and it vanishes. Read as still
	// there, its row would be restored and one more recording evicted that the budget never needed.
	_, err := s.fileSize(path)
	return err != nil
}

func emptyResult(total, capBytes int64) SweepResult {
	return SweepResult{DeletedIDs: []int64{}, TotalAfterBytes: total, CapBytes: capBytes}
}

// runEvery calls pass after initialDelay and then interval after each pass ends, until ctx is done.
func runEvery(ctx context.Context, log *slog.Logger, initialDelay, interval time.Duration, pass func(context.Context)) {
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runGuarded(ctx, log, pass)
		timer.Reset(interval)
	}
}

// runGuarded runs one pass and turns a panic in it into a logged error, so it skips only that pass
// and the next tick tries again. The release build has no stderr, so a panic left to escape would end
// the whole app, and OBS with it, mid-recording. A pass cut off part way leaves nothing a later one
// could act on wrongly: every lock it takes is released by a defer, a sweep's claim changes nothing in
// the database, so a file is unlinked only by the pass that claimed its row, and a folder marked as
// cleared of unfinished copies only has a leftover kept for the next run.
func runGuarded(ctx context.Context, log *slog.Logger, pass func(context.Context)) {
	defer func() {
		if failure := recover(); failure != nil {
			log.Error("retention: a pass failed unexpectedly, the next one tries again", "panic", failure,
				"stack", string(debug.Stack()))
		}
	}()
	pass(ctx)
}
