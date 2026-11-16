package fsm

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// Every 0.1.x before the adoption floors adopted the unreferenced recordings in its roots by their
// names alone, and a root may be where the user's own OBS saves too, so an upgraded library may hold
// the user's own recordings as unstarred gsi_only rows, first in line for retention's delete and the
// archiver's move. Once, on the first boot whose floors are saved, those rows are released: each
// leaves the library and its file stays where it is, below its folder's floor, as the floors would
// have had it. Then adoptionReleaseFile is written next to the floors, exactly
// {"version":1,"releasedAtMs":<epoch ms>,"rows":<rows released>}, and while that file is there the
// release never runs again, even if the floors file goes.
//
// 0.1.x (CrashRecoveryRunner.releaseRowsAdoptedBeforeTheFloors) does the same under the same file, so
// whichever app boots first on a library does the release and the other then skips it. Both only
// check that the file is there: one that can't be checked counts as there.
const adoptionReleaseFile = "orphan-adoption-release.json"

const adoptionReleaseVersion = 1

// appOnlyBasename matches the names only this app writes, never the user's own OBS: an OBS name the
// archiver prefixed with a row's "<id>-", and a clip's, archived or not.
var appOnlyBasename = regexp.MustCompile(
	`^(?:\d+-\d{4}-\d{2}-\d{2} \d{2}-\d{2}-\d{2}(?: \(\d+\))?\.(?:mp4|mkv|mov)|(?:clip-\d+-)?\d+-clip-\d+\.mp4)$`)

// releaseRowsAdoptedBeforeTheFloors releases, once, the rows earlier boots adopted before any floor
// existed. Each unstarred gsi_only row created before the cutoff that still holds a video leaves the
// library; a row with clips (or markers or pauses, which no import writes) keeps itself and them and
// drops only its video, so retention leaves the file alone. No file is touched. Kept as they are:
//
//   - a row whose file name, less the row's own "<id>-", is still an archived name or a clip's
//     (appOnlyBasename): residue only this app makes;
//   - a row whose file is the source of another row's archived copy (that copy's name less its
//     "<id>-", and the same size). When the copy reads whole end to end (judgeCopy), the file was
//     adopted when the archiver failed to delete it, and retention reclaims it, as before the floors.
//     When the copy lacks data the file holds (an older archiver's copy cut short, which a boot
//     re-linked its row to while the file's drive was out), or the two can't be read, the file may be
//     the only whole original of that row's recording. This app puts no row back on an original, so
//     released, those bytes would sit unlisted below the floor for good; the adopted row keeps them in
//     the library instead. A copy that differs where it holds data is no reason to keep the row, as in
//     0.1.x. A copy whose row the release looks at counts only once that row is known to stay with its
//     video: the archiver's copy of a user's file adopted before the floors and the source it couldn't
//     delete, adopted again, would otherwise keep each other, and a source released beside a copy whose
//     row stays would be deleted by the orphan scan as one left behind;
//   - a row whose file its folder's floor admits (modified since): released, it would only be adopted
//     again;
//   - a row with a clip still to be cut from its video, or one starred or moved since it was read.
//
// It runs after the journal is replayed, since a link may reach back before the floor and never takes
// a file a row still has, and before the orphan scan, under the maintenance lock. A recording that
// crashed with no path before this boot and is still journaled (its recovery failed, or its folder
// couldn't be read) is linked on a later boot, and that link reaches back past the floor only for a
// video folder that had none when that boot began. So while the video folder had no stored floor at
// this boot's start and such a recording waits, the release waits too: a file released now would be
// there for that link to take. With a stored floor it doesn't wait, since a released file sits below
// that floor, where no link or import reaches. Nothing bounds that wait (a video folder on a drive
// that mounts after sign-in can't be read at any boot), so until the release has run in this process,
// retention is held off the rows it would look at (AdoptedRowsHeldBefore).
//
// The marker is written only once the transaction commits, so a boot that fails retries. The cutoff
// is the earliest floor the floors file held before this boot changed it, so a retry never releases
// a row adopted under a floor: an adoption always comes more than the quiescence window after its
// floor. With no floor read (no file, or one that couldn't be read) there is no cutoff, and every such
// row goes, whenever it was created: a row's created_at is the clock of the boot that adopted it, so
// this boot's own clock could only add its error, and a boot running behind (a reset CMOS clock
// before time sync) would release nothing and still write the marker.
func (r *Recovery) releaseRowsAdoptedBeforeTheFloors(ctx context.Context) {
	if adoptedRowsReleased(r.dataDir) {
		r.adoptedHeldBefore.Store(math.MinInt64)
		return
	}
	// Read before the scan below adds or drops a root's floor.
	before := r.floorsBeforeThisBoot()
	cutoff := int64(math.MaxInt64)
	for _, from := range before {
		cutoff = min(cutoff, from)
	}
	// From here on retention is held off only the rows this release looks at.
	r.adoptedHeldBefore.Store(cutoff)
	config := r.settings.Get()
	var archives []string
	for _, location := range config.StorageLocations {
		archives = append(archives, location.Path)
	}
	floors := r.adoptionFloors(config.VideoDir, archives, true)
	if floors.floors == nil {
		return // not saved: the next boot releases
	}
	failed := func(err error) {
		r.log.Warn("fsm: could not release the rows adopted before the adoption floors; the next boot tries again", "err", err)
	}
	if _, stored := before[adoptionFloorKey(config.VideoDir)]; !stored && strings.TrimSpace(config.VideoDir) != "" {
		waiting, err := r.crashedRecordingStillJournaled(ctx)
		if err != nil {
			failed(err)
			return
		}
		if waiting {
			r.log.Info("fsm: releasing the rows adopted before the adoption floors once no crashed recording waits in the journal for a video folder with no floor")
			return
		}
	}
	adopted, err := r.store.FindAdoptedBefore(ctx, cutoff)
	if err != nil {
		failed(err)
		return
	}
	copies, err := r.readArchivedCopies(ctx)
	if err != nil {
		failed(err)
		return
	}
	adoptedIDs := make(map[int64]bool, len(adopted))
	for _, row := range adopted {
		adoptedIDs[row.ID] = true
	}
	// The adopted rows that keep their video. A row the transaction can't release stays too, so the
	// rows whose file one of them holds a whole copy of are decided after it.
	staying := map[int64]bool{}
	var undecided []releaseCandidate
	kept := 0
	for _, row := range adopted {
		owners := map[int64]bool{}
		if keepsAdoptedRow(row, copies.videos, adoptedIDs, floors, owners) {
			kept++
			staying[row.ID] = true
		} else {
			undecided = append(undecided, releaseCandidate{row: row, copyOwners: owners})
		}
	}

	var deleted, dropped []store.Match
	err = r.store.InTx(ctx, func(tx *store.Tx) error {
		for len(undecided) > 0 {
			i := nextToDecide(undecided, staying)
			next := undecided[i]
			undecided = append(undecided[:i:i], undecided[i+1:]...)
			if intersects(next.copyOwners, staying) {
				kept++ // a row that stays holds a whole copy of its file
				staying[next.row.ID] = true
				continue
			}
			ok, err := tx.DeleteAdopted(ctx, next.row.ID, next.row.VideoPath)
			if err != nil {
				return err
			}
			if ok {
				deleted = append(deleted, next.row)
				continue
			}
			if ok, err = tx.DropAdoptedVideo(ctx, next.row.ID, next.row.VideoPath); err != nil {
				return err
			}
			if ok {
				dropped = append(dropped, next.row)
				continue
			}
			kept++ // starred or moved since it was read, or a clip is being cut from it
			staying[next.row.ID] = true
		}
		return nil
	})
	if err != nil {
		failed(err)
		return
	}
	// Released: what is left is the library's, the marker or not.
	r.adoptedHeldBefore.Store(math.MinInt64)
	for _, row := range deleted {
		r.log.Warn("fsm: removed a match row adopted before the adoption floors, maybe the user's own recording; its file stays where it is",
			"match", row.ID, "path", row.VideoPath)
	}
	for _, row := range dropped {
		r.log.Warn("fsm: dropped the video of a match row adopted before the adoption floors, maybe the user's own recording, keeping the row for its clips; its file stays where it is",
			"match", row.ID, "path", row.VideoPath)
	}
	released := len(deleted) + len(dropped)
	r.log.Info("fsm: released the match rows adopted before the adoption floors; their files stay where they are",
		"released", released, "kept", kept)
	path := filepath.Join(r.dataDir, adoptionReleaseFile)
	if err := writeAdoptionRelease(path, r.now(), released); err != nil {
		r.log.Warn("fsm: could not record that the rows adopted before the adoption floors are released; the next boot looks again",
			"path", path, "err", err)
	}
}

// AdoptedRowsHeldBefore is for retention. While the release is still owed in this process (it hasn't
// run yet, or it waits or failed), an unstarred gsi_only row created before the time this returns
// (store.Match.AdoptedBefore) is one the release may take out, maybe the user's own OBS recording,
// and the sweeper must not delete it nor the archiver move it: either would do to the user's file
// what the release exists to stop. Once the release has run, or when none is owed, it returns
// math.MinInt64, which holds no row.
func (r *Recovery) AdoptedRowsHeldBefore() int64 {
	return r.adoptedHeldBefore.Load()
}

// holdAdoptedRowsUntilReleased starts the hold when a release is owed, as the Recovery is built:
// before ReconcileFolders gets to the release, and so before any retention pass can run. Until the
// release reads the floors it is held off every adopted row.
func (r *Recovery) holdAdoptedRowsUntilReleased() {
	r.adoptedHeldBefore.Store(math.MinInt64)
	if !adoptedRowsReleased(r.dataDir) {
		r.adoptedHeldBefore.Store(math.MaxInt64)
	}
}

// floorsBeforeThisBoot is what the floors file held before this boot changed it, by root key: none
// when it couldn't be read. A floor this boot gave a root (flooredThisBoot), whichever step wrote it,
// is this boot's own; every other floor in the file is as an earlier boot left it, since an existing
// floor is never moved.
func (r *Recovery) floorsBeforeThisBoot() map[string]int64 {
	floors, err := readAdoptionFloors(filepath.Join(r.dataDir, adoptionFloorsFile))
	if err != nil {
		return nil
	}
	for key := range floors {
		if r.flooredThisBoot[key] {
			delete(floors, key)
		}
	}
	return floors
}

// releaseCandidate is a row the release may take out, and the adopted rows whose archived copy is a
// whole copy of its file: it stays if one of them does.
type releaseCandidate struct {
	row        store.Match
	copyOwners map[int64]bool
}

// nextToDecide picks the undecided row the release decides next: one whose file a row that stays holds
// a whole copy of, else one whose copies' rows are all decided. Rows holding whole copies of each
// other's files, which are then all archived copies and none a source left behind, go in the order
// read.
func nextToDecide(undecided []releaseCandidate, staying map[int64]bool) int {
	pending := make(map[int64]bool, len(undecided))
	for _, candidate := range undecided {
		pending[candidate.row.ID] = true
	}
	ready := -1
	for i, candidate := range undecided {
		if intersects(candidate.copyOwners, staying) {
			return i
		}
		if ready < 0 && !intersects(candidate.copyOwners, pending) {
			ready = i
		}
	}
	return max(ready, 0)
}

// crashedRecordingStillJournaled reports whether a recording with no path, journaled before this boot,
// is still unfinished once the journal is replayed. One opened since is a live recording.
func (r *Recovery) crashedRecordingStillJournaled(ctx context.Context) (bool, error) {
	unfinished, err := r.store.FindUnfinished(ctx)
	if err != nil {
		return false, err
	}
	for _, session := range unfinished {
		if strings.TrimSpace(session.VideoPath) == "" && session.OpenedAt < r.bootWallMs {
			return true, nil
		}
	}
	return false, nil
}

func intersects(a, b map[int64]bool) bool {
	for id := range a {
		if b[id] {
			return true
		}
	}
	return false
}

// keepsAdoptedRow reports whether a row adopted before the floors keeps its video on its own (see the
// release's rules). A copy owned by one of adopted, the rows the release looks at, is no evidence here:
// it counts only once its row is known to stay. When the row isn't kept, the adopted rows whose copy
// keeps it (copyKeepsSource) are added to copyOwners.
func keepsAdoptedRow(row store.Match, copies map[string][]archivedCopy, adopted map[int64]bool, floors adoptionFloors, copyOwners map[int64]bool) bool {
	file := row.VideoPath
	name := filepath.Base(file)
	own, prefixed := leftoverRemainder(name, strconv.FormatInt(row.ID, 10)+"-")
	if !prefixed {
		own = name
	}
	if appOnlyBasename.MatchString(own) {
		return true
	}
	originals := []string{name}
	if prefixed {
		originals = append(originals, own)
	}
	for _, original := range originals {
		for _, candidate := range copies[original] {
			if settings.NormalizePath(candidate.path) == settings.NormalizePath(file) ||
				!copyKeepsSource(candidate.path, file) {
				continue
			}
			if !adopted[candidate.rowID] {
				return true
			}
			copyOwners[candidate.rowID] = true
		}
	}
	// The stored floor, whether or not this boot holds the folder back from adopting: what counts is
	// whether a later scan would adopt the file again.
	from, ok := floors.floors[adoptionFloorKey(filepath.Dir(file))]
	return adoptionFloor{fromMs: from, set: ok}.admits(fileModifiedMs(file))
}

// copyKeepsSource reports whether a row's archived copy keeps the adopted row on file, the copy's
// source by name: the copy is whole, so retention may reclaim file as a duplicate, or it lacks data
// file holds, or either can't be read (a drive unplugged, say), so file may be the only whole original.
// A copy of another size is no copy of file, and one that differs where it holds data proves nothing.
func copyKeepsSource(copyPath, file string) bool {
	fileInfo, fileErr := os.Stat(file)
	copyInfo, copyErr := os.Stat(copyPath)
	if fileErr != nil || copyErr != nil {
		return true
	}
	if fileInfo.Size() != copyInfo.Size() {
		return false
	}
	switch judgeCopy(copyPath, file) {
	case copyWhole, copyLacking, copyUnreadable:
		return true
	}
	return false
}

// fileModifiedMs is a file's modification time, or the earliest time there is when it can't be read,
// which no floor admits.
func fileModifiedMs(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return math.MinInt64
	}
	return info.ModTime().UnixMilli()
}

// adoptedRowsReleased reports whether the release already ran on this data folder, or can't run at all
// for want of one. A marker that can't be checked counts as there.
func adoptedRowsReleased(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(dataDir, adoptionReleaseFile))
	return !errors.Is(err, fs.ErrNotExist)
}

// writeAdoptionRelease writes the marker as the floors are written, through a temp file and a rename.
func writeAdoptionRelease(path string, releasedAtMs int64, rows int) error {
	content, err := json.MarshalIndent(struct {
		Version      int   `json:"version"`
		ReleasedAtMs int64 `json:"releasedAtMs"`
		Rows         int   `json:"rows"`
	}{adoptionReleaseVersion, releasedAtMs, rows}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
