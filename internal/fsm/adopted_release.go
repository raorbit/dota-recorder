package fsm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
// {"version":1,"releasedAtMs":<epoch ms>,"rows":<rows released>}, with "retry":[<ids>] added only
// when the release kept rows back for a clip still being cut from them, and while that file is there
// the release never runs again, even if the floors file goes: a later boot decides again only the rows
// in retry, and rewrites the file in the same form, adding what it released to rows and dropping retry
// once nothing waits.
//
// 0.1.x does the same under the same file, so whichever app boots first on a library does the release
// and the other then skips it, taking up the retry list where the first left it. Both read the file
// the same way: one that is there but can't be read counts as a release with no rows to decide again,
// and is never rewritten.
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
//   - a row with a clip still to be cut from its video, or one starred or moved since it was read. The
//     first of these, and a row kept only by the copy of one, is written to the marker's retry list
//     and decided again on a later boot.
//
// On every boot, too, the release looks at each row a build that ignores the floors adopted after they
// existed (adoptedPastTheFloors): such a build run again on this data folder, 0.1.x before the floors
// reinstalled over a later one, say, adopts by name alone again, and its rows go by the same rules.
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
	state, done := readAdoptionRelease(r.dataDir)
	switch state {
	case releaseImpossible:
		r.adoptedHeldBefore.Store(math.MinInt64)
		return
	case releaseUnreadable:
		// Holding retention off the adopted rows until the file is mended could last for good, and while
		// they are held they still count against the budget, so other recordings go in their place.
		r.log.Warn("fsm: could not read the record of the release of the rows adopted before the adoption floors; taking it as done with no rows to decide again",
			"path", filepath.Join(r.dataDir, adoptionReleaseFile))
	}
	first := state == releaseOwed
	// Read before the scan below adds or drops a root's floor.
	before := r.floorsBeforeThisBoot()
	cutoff := int64(math.MaxInt64)
	for _, from := range before {
		cutoff = min(cutoff, from)
	}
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
	candidates, err := r.store.FindAdoptedBefore(ctx, math.MaxInt64)
	if err != nil {
		failed(err)
		return
	}
	retry := map[int64]bool{}
	for _, id := range done.retry {
		retry[id] = true
	}
	roots := []string{config.VideoDir}
	for _, archive := range archives {
		if strings.TrimSpace(archive) != "" {
			roots = append(roots, archive)
		}
	}
	// The rows the one-time release looks at, which its marker accounts for: on the first release those
	// created before the cutoff, and later the ones it kept for a clip still being cut. A row in retry
	// created since the release is another one under a reused id.
	once := map[int64]bool{}
	var adopted []store.Match
	held := int64(math.MinInt64)
	switch {
	case first:
		held = cutoff
	case len(retry) > 0:
		held = done.releasedAtMs
	}
	for _, row := range candidates {
		onceRow := row.CreatedAt < cutoff
		if !first {
			onceRow = retry[row.ID] && row.CreatedAt < done.releasedAtMs
		}
		if onceRow {
			once[row.ID] = true
		}
		if onceRow || adoptedPastTheFloors(row, floors, roots) {
			adopted = append(adopted, row)
			if row.CreatedAt >= held && row.CreatedAt < math.MaxInt64 {
				held = row.CreatedAt + 1
			}
		}
	}
	// From here on retention is held off only the rows this release looks at.
	r.adoptedHeldBefore.Store(held)
	if !first && len(adopted) == 0 && len(retry) == 0 {
		return
	}
	if _, stored := before[adoptionFloorKey(config.VideoDir)]; !stored && strings.TrimSpace(config.VideoDir) != "" &&
		(first || len(adopted) > 0) {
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
	// The rows kept only until a clip is cut from them, or from the row holding their copy: once it is,
	// a later boot decides them again.
	waiting := map[int64]bool{}
	err = r.store.InTx(ctx, func(tx *store.Tx) error {
		for len(undecided) > 0 {
			i := nextToDecide(undecided, staying)
			next := undecided[i]
			undecided = append(undecided[:i:i], undecided[i+1:]...)
			if intersects(next.copyOwners, staying) {
				kept++ // a row that stays holds a whole copy of its file
				staying[next.row.ID] = true
				if intersects(next.copyOwners, waiting) {
					waiting[next.row.ID] = true
				}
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
			cutting, err := tx.HasClipBeingCut(ctx, next.row.ID)
			if err != nil {
				return err
			}
			if cutting {
				waiting[next.row.ID] = true
			}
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
	var stillWaiting []int64
	for id := range waiting {
		if once[id] {
			stillWaiting = append(stillWaiting, id)
		}
	}
	slices.Sort(stillWaiting)
	if !first && slices.Equal(stillWaiting, done.retry) {
		return
	}
	releasedOnce := 0
	for _, row := range append(deleted, dropped...) {
		if once[row.ID] {
			releasedOnce++
		}
	}
	if len(stillWaiting) > 0 {
		r.log.Info("fsm: keeping match rows adopted before the adoption floors until the clips being cut from them are done; a later boot looks at them again",
			"rows", stillWaiting)
	}
	releasedAtMs, rows := r.now(), releasedOnce
	if !first {
		releasedAtMs, rows = done.releasedAtMs, done.rows+releasedOnce
	}
	path := filepath.Join(r.dataDir, adoptionReleaseFile)
	if err := writeAdoptionRelease(path, releasedAtMs, rows, stillWaiting); err != nil {
		r.log.Warn("fsm: could not record that the rows adopted before the adoption floors are released; the next boot looks again",
			"path", path, "err", err)
	}
}

// AdoptedRowsHeldBefore is for retention. Until the release has run in this process (it hasn't run
// yet, or it waits or failed), an unstarred gsi_only row created before
// the time this returns (store.Match.AdoptedBefore) is one the release may take out, maybe the user's
// own OBS recording, and the sweeper must not delete it nor the archiver move it: either would do to
// the user's file what the release exists to stop. Once the release has run, or when there is no data
// folder to run it in, it returns math.MinInt64, which holds no row.
func (r *Recovery) AdoptedRowsHeldBefore() int64 {
	return r.adoptedHeldBefore.Load()
}

// holdAdoptedRowsUntilReleased starts the hold as the Recovery is built: before ReconcileFolders gets
// to the release, and so before any retention pass can run. Every boot owes a release, if only of the
// rows adopted past the floors, so until the release has read the rows it looks at, retention is held
// off every adopted row.
func (r *Recovery) holdAdoptedRowsUntilReleased() {
	r.adoptedHeldBefore.Store(math.MinInt64)
	if state, _ := readAdoptionRelease(r.dataDir); state != releaseImpossible {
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

// adoptedPastTheFloors reports whether a build that ignores the floors adopted row after they existed:
// its file predates the floor of every folder it can have been adopted from, and the row came after
// those floors. A build that keeps the floors never adopts a file older than its folder's floor. A file
// still where it was adopted is judged by its own folder's floor. One the archiver moved (named "<id>-"
// for this row) can have come from any root, so every root's floor must be set, older than the row and
// newer than the file. A row created before a floor tells nothing: a folder chosen again starts from a
// new floor, which a row adopted under the old one predates. A file that can't be read tells nothing
// either, and a folder with no floor (one no boot could read yet) keeps its rows.
func adoptedPastTheFloors(row store.Match, floors adoptionFloors, roots []string) bool {
	file := row.VideoPath
	if strings.TrimSpace(file) == "" || !isRegularFile(file) {
		return false
	}
	modified := fileModifiedMs(file)
	if modified == math.MinInt64 {
		return false
	}
	// The stored floor, whether or not this boot holds the folder back from adopting, as for the rows
	// kept above.
	stored := func(folder string) adoptionFloor {
		if strings.TrimSpace(folder) == "" {
			return adoptionFloor{}
		}
		from, ok := floors.floors[adoptionFloorKey(folder)]
		return adoptionFloor{fromMs: from, set: ok}
	}
	parent := filepath.Dir(file)
	if !stored(parent).set {
		return false
	}
	folders := []string{parent}
	if strings.HasPrefix(filepath.Base(file), strconv.FormatInt(row.ID, 10)+"-") {
		folders = roots
	}
	for _, folder := range folders {
		floor := stored(folder)
		if !floor.set || row.CreatedAt < floor.fromMs || floor.admits(modified) {
			return false
		}
	}
	return true
}

// releaseState is what the marker says of the release on this data folder.
type releaseState int

const (
	// releaseOwed: no marker, so the one-time release is still to run.
	releaseOwed releaseState = iota
	// releaseDone: the marker was read.
	releaseDone
	// releaseUnreadable: a marker is there but can't be read. It counts as done, with no rows to decide
	// again.
	releaseUnreadable
	// releaseImpossible: there is no data folder to keep a marker in.
	releaseImpossible
)

// adoptionRelease is the marker's content: when the one-time release ran, how many rows it and the
// boots that took up its retry list have released, and the rows still kept for a clip being cut.
type adoptionRelease struct {
	releasedAtMs int64
	rows         int
	retry        []int64 // sorted
}

// readAdoptionRelease reads the marker. It is read only when releasedAtMs is a whole number that fits
// in 64 bits and rows one that fits in 32, each written without a fraction or an exponent, as the
// other app takes them. retry, when it is a list, gives the ids in it that are such whole numbers,
// passing over any other entry; anything else under retry gives none.
func readAdoptionRelease(dataDir string) (releaseState, adoptionRelease) {
	if strings.TrimSpace(dataDir) == "" {
		return releaseImpossible, adoptionRelease{}
	}
	content, err := os.ReadFile(filepath.Join(dataDir, adoptionReleaseFile))
	if errors.Is(err, fs.ErrNotExist) {
		return releaseOwed, adoptionRelease{}
	}
	if err != nil {
		return releaseUnreadable, adoptionRelease{}
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	var marker map[string]any
	if err := decoder.Decode(&marker); err != nil {
		return releaseUnreadable, adoptionRelease{}
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return releaseUnreadable, adoptionRelease{}
	}
	releasedAtMs, ok := wholeNumber(marker["releasedAtMs"], 64)
	if !ok {
		return releaseUnreadable, adoptionRelease{}
	}
	rows, ok := wholeNumber(marker["rows"], 32)
	if !ok {
		return releaseUnreadable, adoptionRelease{}
	}
	var retry []int64
	if ids, isList := marker["retry"].([]any); isList {
		for _, entry := range ids {
			if id, ok := wholeNumber(entry, 64); ok {
				retry = append(retry, id)
			}
		}
	}
	slices.Sort(retry)
	return releaseDone, adoptionRelease{releasedAtMs: releasedAtMs, rows: int(rows), retry: slices.Compact(retry)}
}

// wholeNumber reads value as a JSON integer that fits in bits: a number written with neither a
// fraction nor an exponent, so 1.0 and 1e3 are not.
func wholeNumber(value any, bits int) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok || strings.ContainsAny(number.String(), ".eE") {
		return 0, false
	}
	parsed, err := strconv.ParseInt(number.String(), 10, bits)
	return parsed, err == nil
}

// writeAdoptionRelease writes the marker as the floors are written, through a temp file and a rename.
// retry is written only when it holds a row.
func writeAdoptionRelease(path string, releasedAtMs int64, rows int, retry []int64) error {
	content, err := json.MarshalIndent(struct {
		Version      int     `json:"version"`
		ReleasedAtMs int64   `json:"releasedAtMs"`
		Rows         int     `json:"rows"`
		Retry        []int64 `json:"retry,omitempty"`
	}{adoptionReleaseVersion, releasedAtMs, rows, retry}, "", "  ")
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
