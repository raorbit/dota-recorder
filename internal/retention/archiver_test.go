package retention

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// hugeFree is a drive with room for anything unless a test says otherwise.
const hugeFree = 1_000 * gib

type archiveFixture struct {
	*fixture
	freeByDir map[string]int64
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	return &archiveFixture{fixture: newFixture(t, "ssd"), freeByDir: map[string]int64{}}
}

func (f *archiveFixture) freeSpace(path string) (uint64, uint64, error) {
	free, ok := f.freeByDir[settings.NormalizePath(path)]
	if !ok {
		free = hugeFree
	}
	return uint64(free), uint64(hugeFree), nil
}

// archiver skips the flush to the disk, which waits out the whole drive's write cache and takes
// seconds on a busy machine. The tests about flushing put their own back.
func (f *archiveFixture) archiver(sweeper *Sweeper, adjust ...func(*ArchiverOptions)) *Archiver {
	opts := ArchiverOptions{Sweeper: sweeper, Logger: quietLog(), DiskSpace: f.freeSpace, SyncFile: func(string) error { return nil }}
	for _, a := range adjust {
		a(&opts)
	}
	return NewArchiver(opts)
}

func (f *archiveFixture) archive(a *Archiver) ArchiveResult {
	f.t.Helper()
	result, err := a.Archive(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// seedIn is the archiver tests' recording: the thumbnail sits in a thumbs folder beside the video.
func (f *archiveFixture) seedIn(dir, video, thumb string, size, playedAt int64, starred bool) int64 {
	return f.seedMatch(dir, filepath.Join(dir, "thumbs"), video, thumb, size, size, playedAt, starred)
}

// crossVolume makes every rename fail the way one between drives does, so the copy path runs.
func crossVolume(o *ArchiverOptions) {
	o.Rename = func(oldPath, newPath string) error {
		return &os.LinkError{Op: "rename", Old: oldPath, New: newPath, Err: windows.ERROR_NOT_SAME_DEVICE}
	}
}

func prefixed(id int64, name string) string {
	return strconv.FormatInt(id, 10) + "-" + name
}

func TestTheOldestRecordingMovesToTheArchiveAndItsRowIsRepointed(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	newer := f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	dstVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	dstThumb := filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg"))
	if exists(f.at("old.mp4")) || !exists(dstVideo) || !exists(dstThumb) || !exists(f.at("new.mp4")) {
		t.Fatal("the oldest should move under its id-prefixed name and the newest stay")
	}
	moved := f.match(oldest)
	if moved.VideoPath != dstVideo || moved.ThumbPath != dstThumb || moved.FileSizeBytes == nil || *moved.FileSizeBytes != gib {
		t.Fatalf("moved row = %+v", moved)
	}
	if f.match(newer).VideoPath != f.at("new.mp4") {
		t.Fatal("the newer row should be untouched")
	}
}

func TestTheOldestClipMovesToTheArchiveAndItsRowIsRepointed(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	parent := f.seedIn(f.videoDir, "match.mp4", "match.jpg", gib, 2_000, false)
	clip := f.seedClip(f.videoDir, filepath.Join(f.videoDir, "thumbs"), parent, "clip.mp4", "clip.jpg", gib, gib, 1_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if len(result.MovedIDs) != 0 {
		t.Fatalf("moved = %v, clips are not listed", result.MovedIDs)
	}
	clipPrefix := "clip-" + strconv.FormatInt(clip, 10) + "-"
	dstVideo := filepath.Join(archive, clipPrefix+"clip.mp4")
	dstThumb := filepath.Join(archive, "thumbs", clipPrefix+"clip.jpg")
	if exists(f.at("clip.mp4")) || !exists(dstVideo) || !exists(dstThumb) {
		t.Fatal("the clip should move under its clip-prefixed name")
	}
	moved, ok := f.clip(clip)
	if !ok || moved.VideoPath != dstVideo || moved.ThumbPath != dstThumb {
		t.Fatalf("moved clip = %+v", moved)
	}
	if f.match(parent).VideoPath != f.at("match.mp4") {
		t.Fatal("the parent recording should stay")
	}
}

func TestArchivesFillInListOrder(t *testing.T) {
	f := newArchiveFixture(t)
	first := f.addArchive("hdd1", 1)
	second := f.addArchive("hdd2", 10)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "a.mp4", "a.jpg", gib, 1_000, false)
	mid := f.seedIn(f.videoDir, "b.mp4", "b.jpg", gib, 2_000, false)
	newest := f.seedIn(f.videoDir, "c.mp4", "c.jpg", gib, 3_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest, mid}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	if got := f.match(oldest).VideoPath; got != filepath.Join(first, prefixed(oldest, "a.mp4")) {
		t.Fatalf("oldest = %q", got)
	}
	if got := f.match(mid).VideoPath; got != filepath.Join(second, prefixed(mid, "b.mp4")) {
		t.Fatalf("mid = %q", got)
	}
	if got := f.match(newest).VideoPath; got != f.at("c.mp4") {
		t.Fatalf("newest = %q", got)
	}
}

func TestAnArchiveWithoutPhysicalRoomIsSkipped(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.freeByDir[settings.NormalizePath(archive)] = gib / 2
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if len(result.MovedIDs) != 0 || !exists(f.at("old.mp4")) || exists(filepath.Join(archive, prefixed(oldest, "old.mp4"))) {
		t.Fatalf("nothing should move: %+v", result)
	}
}

// An archive at a drive's root whose archived files are all gone may be a stick that took the
// drive's letter, so nothing is moved onto it and the next archive takes the file.
func TestADriveRootArchiveHoldingNoneOfItsFilesIsPassedOver(t *testing.T) {
	f := newArchiveFixture(t)
	root := f.addArchive("e", 10)
	next := f.addArchive("f", 10)
	f.setCapGB(1)
	archivedFile := filepath.Join(root, "7-gone.mp4")
	archived := f.insertMatch(archivedFile, "", ptr(gib), true, 500)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)

	result := f.archive(f.archiver(asDriveRoot(f.sweeper(), root)))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	if got := f.match(oldest).VideoPath; got != filepath.Join(next, prefixed(oldest, "old.mp4")) {
		t.Fatalf("oldest = %q, it should go to the next archive", got)
	}
	if exists(filepath.Join(root, prefixed(oldest, "old.mp4"))) {
		t.Fatal("nothing should land on the drive's root")
	}
	if got := f.match(archived).VideoPath; got != archivedFile {
		t.Fatalf("archived = %q, its row must be kept", got)
	}
}

// A drive-root archive no row points into yet, or one still holding an archived file, takes files as
// any archive does.
func TestADriveRootArchiveTakesFilesWhenNothingSaysItIsAnotherDrive(t *testing.T) {
	for _, holding := range []bool{false, true} {
		f := newArchiveFixture(t)
		root := f.addArchive("e", 10)
		f.setCapGB(1)
		if holding {
			f.seedIn(root, "7-there.mp4", "7-there.jpg", 1024, 500, true)
		}
		oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
		f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)

		result := f.archive(f.archiver(asDriveRoot(f.sweeper(), root)))

		if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) || f.match(oldest).VideoPath != filepath.Join(root, prefixed(oldest, "old.mp4")) {
			t.Fatalf("holding %v: moved = %v, the oldest should land on the drive's root", holding, result.MovedIDs)
		}
	}
}

func TestStarredRecordingsMoveBeforeUnstarredOnes(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	unstarredOlder := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	starredNewer := f.seedIn(f.videoDir, "star.mp4", "star.jpg", gib, 2_000, true)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{starredNewer}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	if got := f.match(starredNewer).VideoPath; got != filepath.Join(archive, prefixed(starredNewer, "star.mp4")) {
		t.Fatalf("starred = %q", got)
	}
	if got := f.match(unstarredOlder).VideoPath; got != f.at("old.mp4") {
		t.Fatalf("unstarred = %q", got)
	}
}

func TestWithNoArchiveDrivesNothingMoves(t *testing.T) {
	f := newArchiveFixture(t)
	f.setCapGB(50)
	id := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if len(result.MovedIDs) != 0 || f.match(id).VideoPath != f.at("old.mp4") {
		t.Fatalf("result = %+v", result)
	}
}

func TestTheGloballyOldestIsSweptWhenTotalExceedsTheSumOfCaps(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 1)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "a.mp4", "a.jpg", gib, 1_000, false)
	mid := f.seedIn(f.videoDir, "b.mp4", "b.jpg", gib, 2_000, false)
	newest := f.seedIn(f.videoDir, "c.mp4", "c.jpg", gib, 3_000, false)

	f.archive(f.archiver(f.sweeper()))

	if f.match(oldest).VideoPath != "" {
		t.Fatal("the globally oldest should be swept")
	}
	if got := f.match(mid).VideoPath; got != filepath.Join(archive, prefixed(mid, "b.mp4")) {
		t.Fatalf("mid = %q", got)
	}
	if got := f.match(newest).VideoPath; got != f.at("c.mp4") {
		t.Fatalf("newest = %q", got)
	}
}

func TestACrossVolumeMoveKeepsTheSourceWhenTheRepointFails(t *testing.T) {
	f := newArchiveFixture(t)
	f.addArchive("hdd", 10)
	f.setCapGB(1)
	hooked := &hookedStore{Store: f.db, failRepoint: true}
	// The candidate is tiny so the real copy is cheap; the large newer one only pushes over the cap.
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 4*1024, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 2*gib, 2_000, false)
	sweeper := f.sweeper(func(o *SweeperOptions) { o.Store = hooked })

	result := f.archive(f.archiver(sweeper, crossVolume))

	if len(result.MovedIDs) != 0 {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	if !exists(f.at("old.mp4")) || sizeOn(t, f.at("old.mp4")) != 4*1024 {
		t.Fatal("the source must never be deleted before the row points at the destination")
	}
	if got := f.match(oldest).VideoPath; got != f.at("old.mp4") {
		t.Fatalf("row = %q, it must still point at the source", got)
	}
}

func TestACrossVolumeMoveCopiesRepointsThenDeletesTheSource(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 4*1024, 2_000, false)

	result := f.archive(f.archiver(f.sweeper(), crossVolume))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	dst := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	if !exists(dst) || sizeOn(t, dst) != 2*gib || exists(f.at("old.mp4")) {
		t.Fatal("the destination should hold the bytes and the source be gone")
	}
	if exists(filepath.Join(f.videoDir, "thumbs", "old.jpg")) {
		t.Fatal("the source thumbnail should be gone too")
	}
	row := f.match(oldest)
	if row.VideoPath != dst || row.ThumbPath != filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg")) ||
		row.FileSizeBytes == nil || *row.FileSizeBytes != 2*gib {
		t.Fatalf("row = %+v", row)
	}
}

func TestACrossVolumeCopyIsFlushedBeforeTheRepointAndTheDelete(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	// Sparse, so the copy is cheap. Moving it alone brings the active drive under its cap.
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 4*1024, 2_000, false)
	srcVideo, srcThumb := f.at("old.mp4"), filepath.Join(f.videoDir, "thumbs", "old.jpg")
	dstVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	dstThumb := filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg"))
	var synced []string
	recordSyncs := func(o *ArchiverOptions) {
		o.SyncFile = func(path string) error {
			if !exists(srcVideo) || !exists(srcThumb) || f.match(oldest).VideoPath != srcVideo {
				t.Errorf("%s was flushed after the repoint or a source delete", path)
			}
			synced = append(synced, path)
			return syncFile(path)
		}
	}

	result := f.archive(f.archiver(f.sweeper(), crossVolume, recordSyncs))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) || f.match(oldest).VideoPath != dstVideo || exists(srcVideo) {
		t.Fatalf("the move should complete: %+v", result)
	}
	// The data before the copy takes its name, then the name.
	want := []string{dstVideo + partialSuffix, dstVideo, dstThumb + partialSuffix, dstThumb}
	if !reflect.DeepEqual(synced, want) {
		t.Fatalf("flushed %v, want %v", synced, want)
	}
}

func TestAReadOnlyRecordingIsArchivedAcrossVolumesAndStaysReadOnly(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 4*1024, 2_000, false)
	srcVideo, srcThumb := f.at("old.mp4"), filepath.Join(f.videoDir, "thumbs", "old.jpg")
	for _, path := range []string{srcVideo, srcThumb} {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	dstVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	dstThumb := filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg"))
	// The real copy carries the read-only attribute over, and the real flush needs the file writable.
	realFlush := func(o *ArchiverOptions) { o.SyncFile = syncFile }

	result := f.archive(f.archiver(f.sweeper(), crossVolume, realFlush))

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) {
		t.Fatalf("moved = %v, the read-only recording should move", result.MovedIDs)
	}
	row := f.match(oldest)
	if row.VideoPath != dstVideo || row.ThumbPath != dstThumb || exists(srcVideo) || exists(srcThumb) {
		t.Fatalf("row = %+v, the files should be archived and the sources gone", row)
	}
	for _, path := range []string{dstVideo, dstThumb} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o200 != 0 {
			t.Errorf("%s lost the read-only attribute the user set", path)
		}
		if exists(path + partialSuffix) {
			t.Errorf("%s was left behind", path+partialSuffix)
		}
	}
}

// A failed repoint leaves the finished copy under the archived name, read-only like its source. A
// rename can't replace a read-only file, so unless the next attempt can, every pass would copy the
// whole file again and fail.
func TestAReadOnlyCopyLeftByAFailedRepointDoesNotBlockTheNextAttempt(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 2)
	f.setCapGB(1)
	// The newer recording is too big for the archive's cap, so only the oldest is tried.
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 4*1024, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 5*gib/2, 2_000, false)
	srcVideo, srcThumb := f.at("old.mp4"), filepath.Join(f.videoDir, "thumbs", "old.jpg")
	for _, path := range []string{srcVideo, srcThumb} {
		if err := os.Chmod(path, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	dstVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	dstThumb := filepath.Join(archive, "thumbs", prefixed(oldest, "old.jpg"))
	hooked := &hookedStore{Store: f.db, failRepoint: true}
	archiver := f.archiver(f.sweeper(func(o *SweeperOptions) { o.Store = hooked }), crossVolume)

	if result := f.archive(archiver); len(result.MovedIDs) != 0 {
		t.Fatalf("moved = %v, the repoint failed", result.MovedIDs)
	}
	if !exists(srcVideo) || f.match(oldest).VideoPath != srcVideo {
		t.Fatal("the source and its row must stay while the row doesn't point at the copy")
	}

	hooked.failRepoint = false
	result := f.archive(archiver)

	if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) {
		t.Fatalf("moved = %v, the next attempt should move it", result.MovedIDs)
	}
	row := f.match(oldest)
	if row.VideoPath != dstVideo || row.ThumbPath != dstThumb || exists(srcVideo) || exists(srcThumb) {
		t.Fatalf("row = %+v, the files should be archived and the sources gone", row)
	}
	for _, path := range []string{dstVideo, dstThumb} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o200 != 0 {
			t.Errorf("%s lost the read-only attribute the user set", path)
		}
		if exists(path + partialSuffix) {
			t.Errorf("%s was left behind", path+partialSuffix)
		}
	}
}

func TestAFailedFlushIsLoggedAndTheMoveStillCompletes(t *testing.T) {
	// A drive whose driver rejects flushes must still take files, or the active drive never empties.
	cases := map[string]int{"the data": 1, "the name": 2}
	for name, failingCall := range cases {
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t)
			archive := f.addArchive("hdd", 10)
			f.setCapGB(1)
			oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)
			f.seedIn(f.videoDir, "new.mp4", "new.jpg", 4*1024, 2_000, false)
			dstVideo := filepath.Join(archive, prefixed(oldest, "old.mp4"))
			var logged bytes.Buffer
			calls := 0
			failingSync := func(o *ArchiverOptions) {
				o.Logger = slog.New(slog.NewTextHandler(&logged, nil))
				o.SyncFile = func(string) error {
					calls++
					if calls == failingCall {
						return errors.New("simulated flush failure")
					}
					return nil
				}
			}

			result := f.archive(f.archiver(f.sweeper(), crossVolume, failingSync))

			if !reflect.DeepEqual(result.MovedIDs, []int64{oldest}) || f.match(oldest).VideoPath != dstVideo {
				t.Fatalf("result = %+v, the oldest should move", result)
			}
			if !exists(dstVideo) || exists(dstVideo+partialSuffix) || exists(f.at("old.mp4")) {
				t.Fatal("the copy should be under its archived name and the source gone")
			}
			if !strings.Contains(logged.String(), "level=WARN") || !strings.Contains(logged.String(), "simulated flush failure") {
				t.Fatalf("the failed flush should be a warning, logged:\n%s", logged.String())
			}
		})
	}
}

// The archive drive drops off during the flush after the rename, which never reached it: plugged back
// in, it holds only the partial. That flush failing must not let the move go on, or the row would
// point at a file that is gone and the source, the only whole copy left, would be deleted. The newer
// recording is too big for the archive's cap, so only the oldest is tried.
func TestACopyGoneWithItsDriveAfterTheRenameFailsTheMoveAndKeepsTheSource(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 2)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 4*1024, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 5*gib/2, 2_000, false)
	srcVideo, srcThumb := f.at("old.mp4"), filepath.Join(f.videoDir, "thumbs", "old.jpg")
	dst := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	droppingDrive := func(o *ArchiverOptions) {
		o.SyncFile = func(path string) error {
			if path != dst {
				return nil
			}
			if err := os.Rename(dst, dst+partialSuffix); err != nil { // what the drive holds once it's back
				t.Error(err)
			}
			return errors.New("the device is not ready")
		}
	}

	result := f.archive(f.archiver(f.sweeper(), crossVolume, droppingDrive))

	if len(result.MovedIDs) != 0 {
		t.Fatalf("moved = %v, the move should fail", result.MovedIDs)
	}
	if !exists(srcVideo) || sizeOn(t, srcVideo) != 4*1024 || !exists(srcThumb) {
		t.Fatal("the source is the only whole copy and must be kept")
	}
	row := f.match(oldest)
	if row.VideoPath != srcVideo || row.ThumbPath != srcThumb {
		t.Fatalf("row = %+v, it must still point at the source", row)
	}
	if exists(dst) {
		t.Fatal("nothing should sit under the archived name")
	}
}

func TestACopyCutShortNeverCarriesTheArchivedName(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 2*gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", 4*1024, 2_000, false)
	dst := filepath.Join(archive, prefixed(oldest, "old.mp4"))
	// CopyFileW sizes its destination to the full length at once, so a copy the process exit cut short
	// is full-size with a zero tail. This one stops there.
	cutShort := func(o *ArchiverOptions) {
		o.CopyFile = func(src, to string) error {
			if to == dst {
				t.Error("the copy should never be written under the archived name")
			}
			if err := os.WriteFile(to, nil, 0o644); err != nil {
				return err
			}
			if err := os.Truncate(to, sizeOn(t, src)); err != nil {
				return err
			}
			return errors.New("the process is gone")
		}
	}

	result := f.archive(f.archiver(f.sweeper(), crossVolume, cutShort))

	if len(result.MovedIDs) != 0 || exists(dst) || exists(dst+partialSuffix) {
		t.Fatalf("nothing should be left on the archive: %+v", result)
	}
	if !exists(f.at("old.mp4")) || f.match(oldest).VideoPath != f.at("old.mp4") {
		t.Fatal("the source and its row should be untouched")
	}
}

// plantFile writes a small file, making its folder first.
func plantFile(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte{1}, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUnfinishedCopiesLeftByAnEarlierRunAreDeleted(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(50)
	thumbs := filepath.Join(archive, "thumbs")
	const name = "2026-01-01 10-00-00"
	match := f.seedIn(f.videoDir, name+".mp4", name+".jpg", 1024, 1_000, false)
	clipName := strconv.FormatInt(match, 10) + "-clip"
	clip := f.seedClip(f.videoDir, filepath.Join(f.videoDir, "thumbs"), match, clipName+".mp4", clipName+".jpg", 1024, 1024, 2_000, false)
	clipPrefix := "clip-" + strconv.FormatInt(clip, 10) + "-"
	stale := []string{
		plantFile(t, filepath.Join(archive, prefixed(match, name+".mp4")+partialSuffix)),
		plantFile(t, filepath.Join(archive, clipPrefix+clipName+".mp4"+partialSuffix)),
		plantFile(t, filepath.Join(thumbs, prefixed(match, name+".jpg")+partialSuffix)),
		plantFile(t, filepath.Join(thumbs, clipPrefix+clipName+".jpg"+partialSuffix)),
	}
	kept := []string{
		plantFile(t, filepath.Join(archive, prefixed(match, name+".mp4"))),
		plantFile(t, filepath.Join(archive, "holiday.mp4.partial")), // not a name the archiver writes
	}

	f.archive(f.archiver(f.sweeper()))

	for _, path := range stale {
		if exists(path) {
			t.Errorf("%s should be deleted", path)
		}
	}
	for _, path := range kept {
		if !exists(path) {
			t.Errorf("%s should be kept", path)
		}
	}
}

// A run that ended mid-copy was most likely moving the oldest unstarred recording, the same one the
// budget sweep evicts first. Its copy has to go before the sweep deletes that recording and nulls its
// row: after that nothing names the copy, and it would stay on the archive drive for good.
func TestTheUnfinishedCopyOfTheRecordingTheSweepEvictsGoesInTheSamePass(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 1) // the budget is 1 GiB on each drive
	f.setCapGB(1)
	oldest := f.seedIn(f.videoDir, "a.mp4", "a.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "b.mp4", "b.jpg", gib, 2_000, false)
	f.seedIn(f.videoDir, "c.mp4", "c.jpg", gib, 3_000, false)
	video := plantFile(t, filepath.Join(archive, prefixed(oldest, "a.mp4")+partialSuffix))
	thumb := plantFile(t, filepath.Join(archive, "thumbs", prefixed(oldest, "a.jpg")+partialSuffix))

	f.archive(f.archiver(f.sweeper()))

	if f.match(oldest).VideoPath != "" {
		t.Fatal("the oldest should be swept")
	}
	if exists(video) || exists(thumb) {
		t.Fatal("the swept recording's unfinished copies should be deleted")
	}
}

// archiveByHand moves a seeded match's video and thumbnail from the video folder into archive under
// the archiver's names and repoints its row there, as a finished move would. It returns the video.
func (f *archiveFixture) archiveByHand(id int64, video, thumb, archive string) string {
	f.t.Helper()
	movedVideo := filepath.Join(archive, prefixed(id, video))
	movedThumb := filepath.Join(archive, "thumbs", prefixed(id, thumb))
	if err := os.MkdirAll(filepath.Dir(movedThumb), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(f.at(video), movedVideo); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.videoDir, "thumbs", thumb), movedThumb); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.db.UpdateVideoPath(ctx, id, movedVideo, movedThumb); err != nil {
		f.t.Fatal(err)
	}
	return movedVideo
}

// A run that ended mid-copy onto hdd1 left "<id>-<name>.partial" there. With hdd1 unplugged at the
// next boot, a pass moved the recording to hdd2 instead, so its row points at "<id>-<name>" on hdd2 by
// the time hdd1 is back and first cleared. The copy is named for the row's own file, which is whole
// on hdd2, so it goes.
func TestTheUnfinishedCopyOfARecordingArchivedElsewhereGoesOnceItsDriveIsBack(t *testing.T) {
	f := newArchiveFixture(t)
	first := f.addArchive("hdd1", 10)
	second := f.addArchive("hdd2", 10)
	f.setCapGB(50)
	const name = "2026-11-14 20-01-02"
	match := f.seedIn(f.videoDir, name+".mp4", name+".jpg", 1024, 1_000, false)
	archived := f.archiveByHand(match, name+".mp4", name+".jpg", second)
	archivedThumb := filepath.Join(second, "thumbs", prefixed(match, name+".jpg"))
	video := plantFile(t, filepath.Join(first, prefixed(match, name+".mp4")+partialSuffix))
	thumb := plantFile(t, filepath.Join(first, "thumbs", prefixed(match, name+".jpg")+partialSuffix))
	// Such a copy of an archived recording that is gone may be all that is left of it, so it stays.
	lost := f.seedIn(f.videoDir, "lost.mp4", "lost.jpg", 1024, 2_000, false)
	if err := os.Remove(f.archiveByHand(lost, "lost.mp4", "lost.jpg", second)); err != nil {
		t.Fatal(err)
	}
	lostCopy := plantFile(t, filepath.Join(first, prefixed(lost, "lost.mp4")+partialSuffix))
	// A row in the video folder whose own name starts with its id: the archiver's copy of it would be
	// "<id>-<id>-...", so "<id>-....partial" is not one.
	early := f.seedIn(f.videoDir, "early.mp4", "early.jpg", 1024, 3_000, false)
	earlyVideo := f.at(prefixed(early, "early.mp4"))
	if err := os.Rename(f.at("early.mp4"), earlyVideo); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.UpdateVideoPath(ctx, early, earlyVideo, filepath.Join(f.videoDir, "thumbs", "early.jpg")); err != nil {
		t.Fatal(err)
	}
	notOurs := plantFile(t, filepath.Join(first, prefixed(early, "early.mp4")+partialSuffix))

	f.archive(f.archiver(f.sweeper()))

	if exists(video) || exists(thumb) {
		t.Fatal("the unfinished copies of the recording archived on hdd2 should be deleted")
	}
	for _, path := range []string{archived, archivedThumb, lostCopy, notOurs, earlyVideo} {
		if !exists(path) {
			t.Errorf("%s should be kept", path)
		}
	}
}

// An archive folder can be the user's own, a whole drive even, and other tools give their in-flight
// files the same suffix. Only the exact copy this archiver writes for a row whose own file is still in
// place may go; anything that merely looks like one stays.
func TestPartialsNotLeftForARowWhoseFileIsStillThereAreLeftAlone(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(50)
	thumbs := filepath.Join(archive, "thumbs")
	const name = "2026-11-14 20-01-02"
	match := f.seedIn(f.videoDir, name+".mp4", name+".jpg", 1024, 1_000, false)
	lost := f.seedIn(f.videoDir, "lost.mp4", "lost.jpg", 1024, 2_000, false)
	if err := os.Remove(f.at("lost.mp4")); err != nil {
		t.Fatal(err)
	}
	// The match's thumbnail copy, which a clip's row points at itself.
	pointedAt := plantFile(t, filepath.Join(thumbs, prefixed(match, name+".jpg")+partialSuffix))
	f.insertClip(match, plantFile(t, f.at("odd.mp4")), pointedAt, ptr(1), 3_000, false)
	leftAlone := []string{
		// rclone's in-flight copy, a download, and a row id with someone else's file name
		plantFile(t, filepath.Join(archive, "2025-06-01 Lisbon.mp4.a1b2c3d4.partial")),
		plantFile(t, filepath.Join(archive, "20-backup.zip.partial")),
		plantFile(t, filepath.Join(archive, prefixed(match, "backup.zip.partial"))),
		// a copy's name for a row that doesn't exist
		plantFile(t, filepath.Join(archive, "999-"+name+".mp4"+partialSuffix)),
		// the video's copy name in thumbs, where only the thumbnail's copy goes
		plantFile(t, filepath.Join(thumbs, prefixed(match, name+".mp4")+partialSuffix)),
		// a copy of a file its row no longer has, which may be the only one left
		plantFile(t, filepath.Join(archive, prefixed(lost, "lost.mp4")+partialSuffix)),
		pointedAt,
	}
	ours := plantFile(t, filepath.Join(archive, prefixed(match, name+".mp4")+partialSuffix))

	f.archive(f.archiver(f.sweeper()))

	if exists(ours) {
		t.Fatal("the archive folder should have been cleared of the match's own leftover")
	}
	for _, path := range leftAlone {
		if !exists(path) {
			t.Errorf("%s should be left alone", filepath.Base(path))
		}
	}
}

// The archiver only lists an archive folder and its thumbs, so this needs a read-only folder that is
// one of them: a layout an import refuses to create, and the rule still has to hold if one exists.
func TestAnUnfinishedCopyInAReadOnlyFolderIsLeftAlone(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(50)
	thumbs := filepath.Join(archive, "thumbs")
	f.update(func(s *settings.Settings) { s.ReadOnlyDirs = []string{thumbs} })
	match := f.seedIn(f.videoDir, "old.mp4", "old.jpg", 1024, 1_000, false)
	video := plantFile(t, filepath.Join(archive, prefixed(match, "old.mp4")+partialSuffix))
	thumb := plantFile(t, filepath.Join(thumbs, prefixed(match, "old.jpg")+partialSuffix))

	f.archive(f.archiver(f.sweeper()))

	if exists(video) {
		t.Fatal("the leftover outside the read-only folder should be deleted")
	}
	if !exists(thumb) {
		t.Fatal("a file in a read-only folder was deleted")
	}
}

// Only a run that ended mid-copy leaves a partial behind, so a run clears each archive folder once
// rather than listing it again on every pass; a folder it couldn't read yet is tried again.
func TestUnfinishedCopiesAreLookedForOncePerFolderPerRun(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	unplugged := filepath.Join(t.TempDir(), "usb")
	f.update(func(s *settings.Settings) {
		s.StorageLocations = append(s.StorageLocations, settings.StorageLocation{ID: "usb", Path: unplugged, CapGB: 10})
	})
	f.setCapGB(50)
	leftover := func(dir, video string) string {
		id := f.seedIn(f.videoDir, video, video+".jpg", 1024, 1_000, false)
		return filepath.Join(dir, prefixed(id, video)+partialSuffix)
	}
	first, onUSB, second := leftover(archive, "a.mp4"), leftover(unplugged, "b.mp4"), leftover(archive, "c.mp4")
	archiver := f.archiver(f.sweeper())

	plantFile(t, first)
	f.archive(archiver)
	if exists(first) {
		t.Fatalf("%s should be deleted by the run's first pass", first)
	}

	// The drive comes back, and a leftover shows up where the first pass already looked.
	plantFile(t, onUSB)
	plantFile(t, second)
	f.archive(archiver)
	if exists(onUSB) {
		t.Errorf("%s should be deleted once its drive is back", onUSB)
	}
	if !exists(second) {
		t.Errorf("%s: a folder already cleared this run shouldn't be listed again", second)
	}

	f.archive(f.archiver(f.sweeper())) // the next run
	if exists(second) {
		t.Errorf("%s should be deleted by the next run", second)
	}
}

func TestASameVolumeMoveIsPutBackWhenTheRepointFails(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	hooked := &hookedStore{Store: f.db, failRepoint: true}
	oldest := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "new.mp4", "new.jpg", gib, 2_000, false)
	sweeper := f.sweeper(func(o *SweeperOptions) { o.Store = hooked })

	result := f.archive(f.archiver(sweeper))

	// The rename already took the source, so it must come back to where the row still points.
	if len(result.MovedIDs) != 0 || !exists(f.at("old.mp4")) || !exists(filepath.Join(f.videoDir, "thumbs", "old.jpg")) {
		t.Fatalf("the files should be back at the source: %+v", result)
	}
	if exists(filepath.Join(archive, prefixed(oldest, "old.mp4"))) {
		t.Fatal("nothing should be left on the archive")
	}
	if got := f.match(oldest).VideoPath; got != f.at("old.mp4") {
		t.Fatalf("row = %q", got)
	}
}

func TestTheArchivedNameCarriesTheMatchIDAndNeverClobbersAnotherFile(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 10)
	f.setCapGB(1)
	bystander := filepath.Join(archive, "clash.mp4")
	if err := os.WriteFile(bystander, []byte{1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	oldest := f.seedIn(f.videoDir, "clash.mp4", "clash.jpg", gib, 1_000, false)
	f.seedIn(f.videoDir, "newer.mp4", "newer.jpg", gib, 2_000, false)

	f.archive(f.archiver(f.sweeper()))

	dst := filepath.Join(archive, prefixed(oldest, "clash.mp4"))
	if f.match(oldest).VideoPath != dst || !exists(dst) {
		t.Fatal("the moved file should land under its id-prefixed name")
	}
	content, err := os.ReadFile(bystander)
	if err != nil || !bytes.Equal(content, []byte{1, 2, 3}) {
		t.Fatalf("the bystander should be intact: %v, %v", content, err)
	}
}

func TestAnUnplaceableFileDoesNotBlockASmallerOneBehindIt(t *testing.T) {
	f := newArchiveFixture(t)
	archive := f.addArchive("hdd", 5)
	f.setCapGB(1)
	// The total equals the 6 GiB budget, so the sweep deletes nothing, while the active drive is
	// still over its own cap. The head is too big for the archive and the tail fits.
	head := f.seedIn(f.videoDir, "head.mp4", "head.jpg", 11*gib/2, 1_000, false)
	tail := f.seedIn(f.videoDir, "tail.mp4", "tail.jpg", gib/2, 2_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{tail}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	if got := f.match(tail).VideoPath; got != filepath.Join(archive, prefixed(tail, "tail.mp4")) {
		t.Fatalf("tail = %q", got)
	}
	if f.match(head).VideoPath != f.at("head.mp4") || !exists(f.at("head.mp4")) {
		t.Fatal("the oversized head should stay where it is")
	}
}

func TestARecordingOnAPrefixSharingSiblingDriveIsNotTheActiveDrives(t *testing.T) {
	f := newArchiveFixture(t)
	vid := filepath.Join(f.root, "vid")
	if err := os.MkdirAll(vid, 0o755); err != nil {
		t.Fatal(err)
	}
	f.update(func(s *settings.Settings) { s.VideoDir = vid })
	f.videoDir = vid
	video2 := f.addArchive("video2", 10)
	f.setCapGB(1)
	// The oldest of all, so a bare prefix match would pick it as the first to move.
	onArchive := f.seedIn(video2, "v2.mp4", "v2.jpg", gib, 500, false)
	activeOldest := f.seedIn(vid, "a.mp4", "a.jpg", gib, 1_000, false)
	activeNewest := f.seedIn(vid, "b.mp4", "b.jpg", gib, 2_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{activeOldest}) {
		t.Fatalf("moved = %v", result.MovedIDs)
	}
	row := f.match(onArchive)
	if row.VideoPath != filepath.Join(video2, "v2.mp4") || row.ThumbPath != filepath.Join(video2, "thumbs", "v2.jpg") {
		t.Fatalf("archive row = %+v", row)
	}
	if !exists(filepath.Join(video2, "v2.mp4")) || sizeOn(t, filepath.Join(video2, "v2.mp4")) != gib ||
		exists(filepath.Join(vid, prefixed(onArchive, "v2.mp4"))) {
		t.Fatal("the sibling drive's recording should be untouched")
	}
	if got := f.match(activeOldest).VideoPath; got != filepath.Join(video2, prefixed(activeOldest, "a.mp4")) {
		t.Fatalf("active oldest = %q", got)
	}
	if got := f.match(activeNewest).VideoPath; got != filepath.Join(vid, "b.mp4") {
		t.Fatalf("active newest = %q", got)
	}
}

func TestAHugeHandEditedCapNeitherEmptiesNorSweepsTheActiveDrive(t *testing.T) {
	f := newArchiveFixture(t)
	// Past what a save accepts, as only a hand-edited settings.json can hold. Wrapped negative, it
	// would put the active drive always over its cap and make every file on it a move or sweep
	// candidate.
	f.setCapGB(9_999_999_999)
	archive := f.addArchive("hdd", 10)
	id := f.seedIn(f.videoDir, "old.mp4", "old.jpg", gib, 1_000, false)

	result := f.archive(f.archiver(f.sweeper(func(o *SweeperOptions) { o.DiskSpace = f.freeSpace })))

	if len(result.MovedIDs) != 0 || f.match(id).VideoPath != f.at("old.mp4") || !exists(f.at("old.mp4")) {
		t.Fatalf("result = %+v, the recording should stay where it is", result)
	}
	if exists(filepath.Join(archive, prefixed(id, "old.mp4"))) {
		t.Fatal("nothing should land on the archive")
	}
}

func TestArchiverRunReturnsWhenTheContextIsCancelled(t *testing.T) {
	f := newArchiveFixture(t)
	cancelled, cancel := contextWithCancel()
	cancel()
	done := make(chan struct{})
	go func() {
		f.archiver(f.sweeper()).Run(cancelled)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}

func TestTheArchiverLeavesARemovedArchiveDriveAlone(t *testing.T) {
	f := newArchiveFixture(t)
	f.setCapGB(1)
	removed := f.addArchive("removed", 100)
	archived := f.seedIn(removed, "1-old.mp4", "1-old.jpg", 5*gib, 500, false)
	f.removeArchives()
	target := f.addArchive("archive", 100)
	active := f.seedIn(f.videoDir, "new.mp4", "new.jpg", 2*gib, 1_000, false)

	result := f.archive(f.archiver(f.sweeper()))

	if !reflect.DeepEqual(result.MovedIDs, []int64{active}) {
		t.Fatalf("moved = %v, want only the recording in the video folder", result.MovedIDs)
	}
	if got := f.match(archived).VideoPath; got != filepath.Join(removed, "1-old.mp4") || !exists(got) {
		t.Fatalf("the recording on the removed drive is now at %q", got)
	}
	if got := f.match(active).VideoPath; filepath.Dir(got) != target {
		t.Fatalf("the active recording went to %q", got)
	}
}
