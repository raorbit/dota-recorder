package retention

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// archiveFreeMarginBytes is left free on an archive drive after a move, so none is filled to zero.
	archiveFreeMarginBytes = 256 * 1024 * 1024

	archiveInitialDelay = 30 * time.Second
	archiveInterval     = 2 * time.Minute

	// partialSuffix marks a copy across volumes that isn't finished. Boot recovery only adopts files
	// with a recording's extension, so it never takes one for an interrupted move's leftover.
	partialSuffix = ".partial"
)

// ArchiverOptions wires an Archiver. It works through the sweeper's store, settings and lock, so the
// two passes can never disagree about any of them.
type ArchiverOptions struct {
	Sweeper *Sweeper
	Logger  *slog.Logger
	// DiskSpace reports a folder's free and total bytes. Defaults to procs.DiskSpace.
	DiskSpace func(path string) (free, total uint64, err error)
	// Rename moves a file within a volume. Defaults to os.Rename.
	Rename func(oldPath, newPath string) error
	// CopyFile copies a file over another, for a move across volumes. Defaults to CopyFileW.
	CopyFile func(src, dst string) error
	// SyncFile flushes a copied file from the cache to the disk. Defaults to syncFile.
	SyncFile func(path string) error
}

// Archiver keeps recent recordings on the fast active drive and moves the oldest onto the archive
// drives, filling each up to its own cap in the order they're configured. The file being recorded has
// no row until it's finalized, so it's never a candidate.
type Archiver struct {
	sweeper   *Sweeper
	store     Store
	settings  *settings.Store
	log       *slog.Logger
	diskSpace func(string) (uint64, uint64, error)
	rename    func(string, string) error
	copyFile  func(string, string) error
	syncFile  func(string) error

	// partialsSwept holds the archive folders already cleared of unfinished copies this run, by
	// normalized path. Only a pass touches it, under the maintenance lock.
	partialsSwept map[string]bool
}

// ArchiveResult is the outcome of a pass: the matches whose recordings moved. Clips that moved aren't
// listed.
type ArchiveResult struct {
	MovedIDs []int64
}

// NewArchiver returns an Archiver.
func NewArchiver(opts ArchiverOptions) *Archiver {
	a := &Archiver{
		sweeper:   opts.Sweeper,
		store:     opts.Sweeper.store,
		settings:  opts.Sweeper.settings,
		log:       opts.Logger,
		diskSpace: opts.DiskSpace,
		rename:    opts.Rename,
		copyFile:  opts.CopyFile,
		syncFile:  opts.SyncFile,
	}
	if a.log == nil {
		a.log = opts.Sweeper.log
	}
	if a.diskSpace == nil {
		a.diskSpace = procs.DiskSpace
	}
	if a.rename == nil {
		a.rename = os.Rename
	}
	if a.copyFile == nil {
		a.copyFile = copyFile
	}
	if a.syncFile == nil {
		a.syncFile = syncFile
	}
	return a
}

// Run archives 30 seconds after it starts, so the core and OBS settle first, and then two minutes after
// each pass ends, until ctx is cancelled.
func (a *Archiver) Run(ctx context.Context) {
	runEvery(ctx, a.log, archiveInitialDelay, archiveInterval, func(ctx context.Context) {
		if _, err := a.Archive(ctx); err != nil {
			a.log.Warn("retention: archive pass failed", "err", err)
		}
	})
}

// Archive runs one pass. It sweeps first, so whatever remains fits the sum of the caps, then, while
// the active drive is over its own cap, moves its files out to the first archive drive with room:
// starred ones first, then oldest first.
func (a *Archiver) Archive(ctx context.Context) (ArchiveResult, error) {
	return a.archive(ctx, 0)
}

type location struct {
	dir      string
	capBytes int64
}

// movable is a recording or a clip, flattened to what a move needs.
type movable struct {
	isClip    bool
	ownerID   int64
	videoPath string
	thumbPath string
	size      int64
	starred   bool
	ageKey    int64
	// held is a row boot recovery holds (SweeperOptions.AdoptedRowsHeldBefore): it counts, but stays.
	held bool
}

// fileNamePrefix keeps a moved file from ever landing on another's archived copy, so replacing an
// existing destination can only overwrite this same file's earlier interrupted move. Clips have their
// own id space. Boot recovery parses these names back.
func (m movable) fileNamePrefix() string {
	if m.isClip {
		return "clip-" + strconv.FormatInt(m.ownerID, 10) + "-"
	}
	return strconv.FormatInt(m.ownerID, 10) + "-"
}

func (m movable) kindLabel() string {
	if m.isClip {
		return "clip"
	}
	return "match"
}

func (a *Archiver) archive(ctx context.Context, protectedID int64) (ArchiveResult, error) {
	a.sweeper.lock.Lock()
	defer a.sweeper.lock.Unlock()

	locations := a.locations()
	var archives []location
	if len(locations) > 1 {
		archives = locations[1:]
	}
	// Before the budget sweep, while each row still has the file its copy was made from. A run that
	// ended mid-copy was most likely moving the oldest unstarred recording, which is also the first one
	// the sweep evicts, and once it is deleted and its row nulled nothing names the copy any more.
	if err := a.removeStalePartials(ctx, archives); err != nil {
		return ArchiveResult{MovedIDs: []int64{}}, err
	}

	if _, err := a.sweeper.sweepLocked(ctx, protectedID); err != nil {
		return ArchiveResult{MovedIDs: []int64{}}, err
	}

	if len(archives) == 0 {
		return ArchiveResult{MovedIDs: []int64{}}, nil
	}

	var all []movable
	matches, err := a.store.FindAllMatches(ctx)
	if err != nil {
		return ArchiveResult{MovedIDs: []int64{}}, err
	}
	heldBefore := a.sweeper.heldBefore()
	for _, m := range matches {
		if strings.TrimSpace(m.VideoPath) == "" {
			continue
		}
		age := m.CreatedAt
		if m.PlayedAt != nil {
			age = *m.PlayedAt
		}
		all = append(all, movable{
			ownerID: m.ID, videoPath: m.VideoPath, thumbPath: m.ThumbPath,
			size: a.sizeOf(m.VideoPath, m.FileSizeBytes), starred: m.Starred, ageKey: age,
			held: m.AdoptedBefore(heldBefore),
		})
	}
	clips, err := a.store.FindAllClips(ctx)
	if err != nil {
		return ArchiveResult{MovedIDs: []int64{}}, err
	}
	for _, c := range clips {
		if strings.TrimSpace(c.VideoPath) == "" {
			continue
		}
		all = append(all, movable{
			isClip: true, ownerID: c.ID, videoPath: c.VideoPath, thumbPath: c.ThumbPath,
			size: a.sizeOf(c.VideoPath, c.FileSizeBytes), starred: c.Starred, ageKey: c.CreatedAt,
		})
	}

	drives := newLibraryDrives(a.sweeper.isVolumeRoot, matches, clips)

	const active = 0
	used := make([]int64, len(locations))
	var queue []movable
	current := a.sweeper.settings.Get()
	for _, mv := range all {
		if current.IsReadOnly(mv.videoPath) {
			continue // another app's file: neither moved nor counted against a drive here
		}
		at := locationOf(mv.videoPath, locations)
		if at < 0 {
			continue // outside every configured drive, for example after the video folder changed
		}
		used[at] += mv.size
		isProtected := !mv.isClip && protectedID != 0 && mv.ownerID == protectedID
		// A held row may be the user's own file, which a move would rename away from their folder.
		if at == active && !isProtected && !mv.held {
			queue = append(queue, mv)
		}
	}
	// Starred keepers reach the safe archive drive first. Deletion stays by age alone.
	slices.SortStableFunc(queue, func(x, y movable) int {
		return cmp.Or(cmp.Compare(starredRank(x), starredRank(y)), cmp.Compare(x.ageKey, y.ageKey))
	})

	movedIDs := []int64{}
	movedClips, unplaced := 0, 0
	for used[active] > locations[active].capBytes && len(queue) > 0 {
		mv := queue[0]
		queue = queue[1:]
		target := a.firstWithHeadroom(locations, used, mv.size, drives)
		if target < 0 {
			// A smaller file later in the queue may still fit, so keep draining.
			unplaced++
			continue
		}
		if a.moveToLocation(ctx, mv, locations[target].dir) {
			used[active] -= mv.size
			used[target] += mv.size
			if mv.isClip {
				movedClips++
			} else {
				movedIDs = append(movedIDs, mv.ownerID)
			}
		}
		// A failed move is left for the next pass.
	}
	if len(movedIDs) > 0 || movedClips > 0 {
		a.log.Info("retention: archiver moved files off the active drive",
			"recordings", len(movedIDs), "clips", movedClips, "match_ids", movedIDs)
	}
	if unplaced > 0 {
		a.log.Warn("retention: files could not be placed on any archive drive this pass (all full by cap or physical space), leaving them on the active drive",
			"files", unplaced)
	}
	return ArchiveResult{MovedIDs: movedIDs}, nil
}

func starredRank(m movable) int {
	if m.starred {
		return 0
	}
	return 1
}

// firstWithHeadroom returns the first archive drive whose cap and real free space both fit size, or -1.
// An archive folder at a drive's root whose archived files are all missing is passed over, since the
// drive holding its letter now may be another one (see libraryDrives).
func (a *Archiver) firstWithHeadroom(locations []location, used []int64, size int64, drives *libraryDrives) int {
	for i := 1; i < len(locations); i++ {
		if used[i]+size > locations[i].capBytes {
			continue
		}
		if !drives.usableDestination(locations[i].dir) {
			a.log.Debug("retention: an archive drive's root holds none of its archived files, leaving it alone", "dir", locations[i].dir)
			continue
		}
		free, _, err := a.diskSpace(locations[i].dir)
		if err != nil {
			// Unplugged or missing: skip it rather than risk a failed move.
			a.log.Debug("retention: free-space probe failed", "dir", locations[i].dir, "err", err)
			continue
		}
		if int64(free) < size+archiveFreeMarginBytes {
			continue
		}
		return i
	}
	return -1
}

// moveToLocation moves a file and its thumbnail, into targetDir\thumbs, and repoints the row. Across
// volumes the order is copy, verify, repoint, then delete the source, so a crash at any point leaves at
// worst a duplicate for boot recovery and never a row pointing at a deleted file. It reports false,
// with the row untouched, when the move fails.
func (a *Archiver) moveToLocation(ctx context.Context, mv movable, targetDir string) bool {
	src := mv.videoPath
	dstVideo := filepath.Join(targetDir, mv.fileNamePrefix()+filepath.Base(src))
	fail := func(err error) bool {
		a.log.Warn("retention: could not archive a file", "kind", mv.kindLabel(), "id", mv.ownerID,
			"from", src, "to", targetDir, "err", err)
		return false
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return fail(err)
	}
	videoRenamed, err := a.stage(src, dstVideo)
	if err != nil {
		return fail(err)
	}

	// The thumbnail is staged the same way. A failure keeps the old thumbnail path, still valid on the
	// source drive, since the video is what matters.
	newThumb := mv.thumbPath
	thumbSrc := ""
	thumbRenamed := false
	if strings.TrimSpace(mv.thumbPath) != "" {
		thumbDir := filepath.Join(targetDir, "thumbs")
		dstThumb := filepath.Join(thumbDir, mv.fileNamePrefix()+filepath.Base(mv.thumbPath))
		err := os.MkdirAll(thumbDir, 0o755)
		if err == nil {
			thumbRenamed, err = a.stage(mv.thumbPath, dstThumb)
		}
		if err != nil {
			a.log.Warn("retention: moved a video but its thumbnail copy failed", "kind", mv.kindLabel(), "id", mv.ownerID, "err", err)
		} else {
			thumbSrc = mv.thumbPath
			newThumb = dstThumb
		}
	}

	// Repoint before deleting any source.
	if mv.isClip {
		err = a.store.UpdateClipVideoPath(ctx, mv.ownerID, dstVideo, newThumb)
	} else {
		_, err = a.store.UpdateVideoPath(ctx, mv.ownerID, dstVideo, newThumb)
	}
	if err != nil {
		// A rename within the volume already took the source, so put it back while the row still
		// points there. A copy across volumes is left under its archived name, a whole duplicate,
		// and the next attempt replaces it.
		if videoRenamed {
			a.renameBack(dstVideo, src)
		}
		if thumbRenamed {
			a.renameBack(newThumb, thumbSrc)
		}
		return fail(err)
	}

	if !videoRenamed {
		a.deleteSource(src)
	}
	if thumbSrc != "" && !thumbRenamed {
		a.deleteSource(thumbSrc)
	}
	a.log.Debug("retention: moved", "kind", mv.kindLabel(), "id", mv.ownerID, "to", dstVideo)
	return true
}

// stage puts a file at dst. A rename within the volume is tried first and reports true: the source is
// gone and the caller must not delete it. Across volumes it copies to a partial name beside dst,
// verifies the size and only then renames the copy to dst, leaving the source for the caller to
// delete after the repoint, and reports false.
//
// The partial name is there because CopyFileW sizes its destination to the full length up front and
// can't be cancelled. A copy cut short by the process exiting would otherwise sit under the
// attributable "<id>-" name at the source's size, and boot recovery would re-link the row to it
// whenever the original's drive came back late.
//
// Both flushes to the disk happen before stage returns, so before the repoint and before the source is
// deleted, and they are what makes that delete safe. CopyFileW returns once the data is in the cache,
// and the repoint commits to the WAL without an fsync (synchronous=NORMAL), so a power cut soon after
// the delete can lose the repoint along with whatever of the copy was still cached. The row then
// points at the deleted source, and boot recovery re-links it to the copy by name and size, a check
// that a copy with zeroed ranges still passes. So the data is flushed before the copy takes its
// attributable name, and the file again after the rename, which has the file system write its
// metadata, the new name included, so the delete on the source's volume can't outlive a rename lost
// on this one. Whichever of the repoint and the delete survive, the row then reaches an intact file.
// Both flushes are best effort, for the reason flush gives, but the copy is checked again after the
// second, so one that went with its drive fails the move.
func (a *Archiver) stage(src, dst string) (bool, error) {
	err := a.rename(src, dst)
	if err == nil {
		return true, nil
	}
	if !isCrossDevice(err) {
		return false, err
	}
	partial := dst + partialSuffix
	readOnly, err := a.copyVerified(src, partial)
	if err != nil {
		os.Remove(partial)
		return false, err
	}
	// Whatever already holds the archived name can only be this file's own earlier copy: one whose
	// repoint failed, say, after a read-only source's copy was made read-only again. A rename can't
	// replace a read-only file, so left as it is, it would fail every later attempt after a whole new
	// copy. The row never points at it, since the row still points at src, so it is made writable to be
	// replaced. Nothing is deleted here, and a failure only fails this attempt.
	if err := makeReplaceable(dst); err != nil {
		os.Remove(partial)
		return false, err
	}
	// The partial sits beside dst, so this is always a rename within one volume.
	if err := os.Rename(partial, dst); err != nil {
		os.Remove(partial)
		return false, err
	}
	a.flush(dst)
	// A flush can also fail because the copy is out of reach: the drive dropped off between the rename
	// and the flush, and the rename may never have reached it, so once it's back it holds only the
	// partial. Going on would repoint the row at a file that is gone and delete the source, the only
	// whole copy left. So the copy must still be there at the source's size, or the move fails and the
	// caller leaves the row and the source as they were. A drive that is there but rejects flushes
	// still passes. Whatever is left under the archived name is overwritten by the next attempt.
	if err := sameSize(dst, src); err != nil {
		return false, err
	}
	// Put back last, once nothing needs the file writable. Failing to only loses the attribute, and
	// failing the move over it would copy the whole file again on every pass.
	if readOnly {
		if err := os.Chmod(dst, 0o444); err != nil {
			a.log.Warn("retention: an archived file lost its read-only attribute", "path", dst, "err", err)
		}
	}
	return false, nil
}

// copyVerified copies src over dst, flushes the copy to the disk and checks it has the source's size.
// It reports whether the copy is meant to be read-only. CopyFileW carries the source's read-only
// attribute over, and a flush needs the file open for writing, so the attribute is cleared here and
// the caller puts it back when it's done flushing.
func (a *Archiver) copyVerified(src, dst string) (readOnly bool, err error) {
	if err := a.copyFile(src, dst); err != nil {
		return false, err
	}
	copied, err := os.Stat(dst)
	if err != nil {
		return false, err
	}
	readOnly = copied.Mode().Perm()&0o200 == 0
	if readOnly {
		// Only the flush needs this, so a failure is left to show up as the flush's warning.
		os.Chmod(dst, 0o666)
	}
	a.flush(dst)
	srcSize, err := statSize(src)
	if err != nil {
		return false, err
	}
	if copied.Size() != srcSize {
		return false, fmt.Errorf("copy size mismatch moving %s -> %s", src, dst)
	}
	return readOnly, nil
}

// makeReplaceable clears the read-only attribute of a regular file at path, so a rename can replace
// it. A path with nothing there is left alone, as is anything that isn't a regular file, which the
// rename then fails on.
func makeReplaceable(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o200 != 0 {
		return nil
	}
	return os.Chmod(path, 0o666)
}

// sameSize checks that copied is still there and as big as its source.
func sameSize(copied, src string) error {
	copiedSize, err := statSize(copied)
	if err != nil {
		return fmt.Errorf("the archived copy is gone after the flush: %w", err)
	}
	srcSize, err := statSize(src)
	if err != nil {
		return err
	}
	if copiedSize != srcSize {
		return fmt.Errorf("the archived copy %s no longer matches %s after the flush", copied, src)
	}
	return nil
}

// flush writes a copy through to the disk. It's a durability improvement, not a gate: a drive whose
// driver rejects flushes, as some virtual and cloud-mounted ones do, would otherwise fail every move,
// and each pass would copy the whole file again under the maintenance lock while nothing ever left
// the active drive, until it filled and recording stopped. Such a drive gets the unflushed copy that
// was all the archiver made before.
func (a *Archiver) flush(path string) {
	if err := a.syncFile(path); err != nil {
		a.log.Warn("retention: could not flush an archived copy to the disk, keeping it unflushed", "path", path, "err", err)
	}
}

// removeStalePartials deletes the unfinished copies a run that exited mid-copy left in the archive
// folders. An archive folder is one the user picked, a whole drive even, and other tools give their
// in-flight files the same suffix, so a file goes only when it is exactly the copy this archiver
// writes for one of the rows: "<prefix><name>.partial", where prefix is that row's "<id>-" or
// "clip-<id>-" and that row's video is still name and still on disk, or is that copy finished on
// another archive drive and still on disk (see partialCopies), or the same in thumbs for its
// thumbnail. The pass holds the maintenance lock, so none of them is a copy still in flight, and the
// file each one copies is still the row's and still there, so only a redundant copy goes. A file a
// row points at is kept even so: boot recovery's thumbnail lookup matches by the id prefix alone, so
// it can link a row to a partial thumbnail. So is one in a read-only folder. Only a run that ended
// mid-copy leaves one, so each folder is cleared once per run; one that can't be read now (an
// unplugged drive) is tried on a later pass. It runs ahead of the pass's budget sweep, which could
// otherwise evict the very recording a leftover copies and leave nothing that names the copy. A copy
// whose row lost its file, or went, before its folder was first cleared in a run (the drive was
// unplugged in the meantime) stays for good: with the row's file gone nothing shows the copy is
// redundant, and with the row gone nothing shows it is this archiver's at all.
func (a *Archiver) removeStalePartials(ctx context.Context, archives []location) error {
	var pending []location
	for _, archive := range archives {
		if a.partialsSwept[settings.NormalizePath(archive.dir)] {
			continue
		}
		if info, err := os.Stat(archive.dir); err != nil || !info.IsDir() {
			continue
		}
		pending = append(pending, archive)
	}
	if len(pending) == 0 {
		return nil
	}
	matches, err := a.store.FindAllMatches(ctx)
	if err != nil {
		return err
	}
	clips, err := a.store.FindAllClips(ctx)
	if err != nil {
		return err
	}
	copies := newPartialCopies(matches, clips, archives)
	current := a.settings.Get()
	if a.partialsSwept == nil {
		a.partialsSwept = map[string]bool{}
	}
	for _, archive := range pending {
		a.partialsSwept[settings.NormalizePath(archive.dir)] = true
		for _, inThumbs := range []bool{false, true} {
			dir := archive.dir
			if inThumbs {
				dir = filepath.Join(archive.dir, "thumbs")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue // unplugged, or nothing archived here yet
			}
			for _, entry := range entries {
				path := filepath.Join(dir, entry.Name())
				if !entry.Type().IsRegular() || !copies.isLeftover(path, inThumbs) || current.IsReadOnly(path) {
					continue
				}
				if err := os.Remove(path); err != nil {
					a.log.Warn("retention: could not delete an unfinished archive copy", "path", path, "err", err)
					continue
				}
				a.log.Info("retention: deleted an unfinished archive copy left by an interrupted move", "path", path)
			}
		}
	}
	return nil
}

// partialCopies are the copies the archiver can have left unfinished for the current rows, by file
// name: each row's video as "<prefix><name>.partial" in an archive folder and its thumbnail the same
// in thumbs, each mapped to the file it copies, plus every path a row points at.
//
// A row the archiver has since moved to an archive folder points at "<prefix><name>" there, and so
// names one more: the copy of the same file it began on another archive drive and never finished,
// moving it here instead (that drive was unplugged when a later pass looked for room, say). That copy
// is the row's own file name with the suffix, mapped to the row's file, the finished copy. Only a file
// in an archive folder counts: one in the video folder whose name happens to start with its row's
// prefix (match 2026's "2026-11-14 20-01-02.mp4", say) was never named by this archiver, nor is that
// name with the suffix.
type partialCopies struct {
	videos     map[string]string
	thumbs     map[string]string
	referenced map[string]struct{}
	// archiveDirs and archiveThumbDirs are the archive folders and their thumbs, normalized.
	archiveDirs      map[string]struct{}
	archiveThumbDirs map[string]struct{}
}

func newPartialCopies(matches []store.Match, clips []store.Clip, archives []location) partialCopies {
	p := partialCopies{
		videos: map[string]string{}, thumbs: map[string]string{}, referenced: map[string]struct{}{},
		archiveDirs: map[string]struct{}{}, archiveThumbDirs: map[string]struct{}{},
	}
	for _, archive := range archives {
		p.archiveDirs[settings.NormalizePath(archive.dir)] = struct{}{}
		p.archiveThumbDirs[settings.NormalizePath(filepath.Join(archive.dir, "thumbs"))] = struct{}{}
	}
	for _, m := range matches {
		p.add(movable{ownerID: m.ID}.fileNamePrefix(), m.VideoPath, m.ThumbPath)
	}
	for _, c := range clips {
		p.add(movable{isClip: true, ownerID: c.ID}.fileNamePrefix(), c.VideoPath, c.ThumbPath)
	}
	return p
}

func (p partialCopies) add(prefix, videoPath, thumbPath string) {
	p.put(p.videos, p.archiveDirs, prefix, videoPath)
	p.put(p.thumbs, p.archiveThumbDirs, prefix, thumbPath)
}

func (p partialCopies) put(copies map[string]string, archivedIn map[string]struct{}, prefix, stored string) {
	if !parsablePath(stored) {
		return // names no file this archiver could have copied
	}
	p.referenced[settings.NormalizePath(stored)] = struct{}{}
	name := filepath.Base(stored)
	copies[prefix+name+partialSuffix] = stored
	if _, archived := archivedIn[settings.NormalizePath(filepath.Dir(stored))]; archived && strings.HasPrefix(name, prefix) {
		copies[name+partialSuffix] = stored
	}
}

// isLeftover reports whether path is one of these copies: named for a row's video (or, in thumbs,
// its thumbnail) that is still in place, and not a file a row points at itself.
func (p partialCopies) isLeftover(path string, inThumbs bool) bool {
	copies := p.videos
	if inThumbs {
		copies = p.thumbs
	}
	copied, ok := copies[filepath.Base(path)]
	if !ok {
		return false
	}
	if _, isReferenced := p.referenced[settings.NormalizePath(path)]; isReferenced {
		return false
	}
	return isRegularFile(path) && isRegularFile(copied)
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (a *Archiver) renameBack(from, to string) {
	if err := a.rename(from, to); err != nil {
		a.log.Warn("retention: could not put a moved file back after a failed repoint, boot recovery will re-link it",
			"from", from, "to", to, "err", err)
	}
}

// deleteSource removes a source the row no longer points at. A failure only leaves a duplicate.
func (a *Archiver) deleteSource(path string) {
	if err := os.Remove(path); err != nil {
		a.log.Warn("retention: an archived source could not be deleted (harmless duplicate)", "path", path, "err", err)
	}
}

// locations is the ordered fill list: the active drive first, then each archive drive.
func (a *Archiver) locations() []location {
	current := a.settings.Get()
	if strings.TrimSpace(current.VideoDir) == "" {
		return nil
	}
	capGB := current.RetentionCapGB
	if capGB <= 0 {
		capGB = defaultCapGB
	}
	out := []location{{dir: current.VideoDir, capBytes: settings.CapBytes(capGB)}}
	for _, l := range current.StorageLocations {
		if strings.TrimSpace(l.Path) == "" || l.CapGB <= 0 {
			continue
		}
		out = append(out, location{dir: l.Path, capBytes: settings.CapBytes(l.CapGB)})
	}
	return out
}

// locationOf returns the index of the drive a file lives under, or -1.
func locationOf(path string, locations []location) int {
	if !parsablePath(path) {
		return -1
	}
	normalized := settings.NormalizePath(path)
	for i, l := range locations {
		if strings.HasPrefix(normalized, settings.DirPrefix(settings.NormalizePath(l.dir))) {
			return i
		}
	}
	return -1
}

// sizeOf is a file's real size, or the row's when it can't be read.
func (a *Archiver) sizeOf(path string, fallback *int64) int64 {
	if parsablePath(path) {
		size, err := statSize(path)
		if err == nil {
			return size
		}
		a.log.Debug("retention: could not stat a file during the archive pass", "path", path, "err", err)
	}
	if fallback != nil {
		return *fallback
	}
	return 0
}
