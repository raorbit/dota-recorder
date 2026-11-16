package fsm

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

// The orphan scan's basename gate can't tell this recorder's files from the user's: OBS writes its
// default "%CCYY-%MM-%DD %hh-%mm-%ss" names whoever drives it, so a recording or archive folder chosen
// where the user's own OBS saves (Videos, say) is full of names that pass. An adopted file becomes a
// match row, and retention then deletes it (no recycle bin) or moves it to an archive drive. So each
// root also has an adoption floor, the time from which its files may be adopted: a root gets one the
// first time a scan reads it, and nothing modified before it is ever adopted or linked. That first
// floor is the scan's start, or just after the newest recorder-named file the folder already holds
// when that is later: a scan on a clock far behind (a reset CMOS clock before time sync, say) would
// otherwise set a floor from before the folder's own history, and once the clock is right every file
// in it would pass. A folder the scan can't read (an unplugged drive) gets no floor until a boot that
// can read it, since what it holds can't be checked. A boot scan that no longer reads a folder drops
// its floor, so a folder chosen again, or an archive drive added back, starts from a new floor: what
// it gained while it wasn't ours is never adopted. A drive that is configured but unplugged is still
// a root and keeps its floor. Only a boot sees the roots, so a folder left and chosen again within
// one run keeps its old floor.
//
// The cost is lopsided on purpose. An orphan the floor turns away only stays on disk, where the user
// can still find it; adopting the user's file hands it to deletion. So an upgraded install never
// adopts what predates the upgrade, a newly chosen folder never adopts what it already held, and when
// the floors can't be read they start again from now (or from what each folder holds). A floor is
// set at the first boot scan after a folder is chosen, not when it's chosen, so a crash orphan
// written there before that boot stays on disk too. What's left: a personal OBS recording made into
// the same folder after its floor, with OBS's default name, is still adopted.
//
// One exception, for linking alone. When the video folder gets its first floor in a boot that
// recovers an unfinished recording with no journaled path (the upgrade boot after a crash mid-match,
// say), the link that claims that recording's file may reach back to the earliest such recording's
// start, less the link window's grace: the journal is evidence this app was recording then, and a
// floor at the scan would turn away the very file the journal is about to claim. The link is still
// held to its recording's own window. The reach-back is never stored, and the folder's floor is the
// scan's like any other, because the floor also gates the import of unclaimed orphans: stored, it
// would admit every default-named file the user's own OBS wrote there from the crashed match on.
//
// So the journal's recovery reads the video folder once, before any link, and works the links' floor
// out from that read without saving it (planLink): a link needs no saved floor, since one that isn't
// saved only comes later next boot. The folder's first floor is saved by the full scan, from its own
// read, except while a recording with no path is still journaled once the journal's recovery is done
// (its recovery failed, or it waits for its folder): then the folder gets no new floor and adopts
// nothing this boot, so the next boot can still reach back for that recording's file, and no import
// splits the file off into a row of its own (heldVideoKey). A video folder that read can't list (a
// drive not mounted yet) leaves such recordings in the journal for a boot that can, rather than
// committing them without their files. An existing floor is never lowered, and archive drives aren't
// recorded into, so they never reach back.
//
// The floors live in their own file in the data folder, never in settings.json: that file is shared
// ground with the other app, and a 0.1.x from before its settings loader kept keys it doesn't know
// refuses a file that carries one. 0.1.x keeps the same file in the same format, so once the
// cut-over points this app at 0.1.x's data folder, the floors 0.1.x set still hold.
const adoptionFloorsFile = "orphan-adoption-floors.json"

const adoptionFloorsVersion = 1

// adoptionFloorKey names a root in the floors file, the way 0.1.x does too: made absolute and
// cleaned, backslash separators, no trailing separator, lower case (Windows paths are
// case-insensitive). strings.ToLower maps rune by rune, which 0.1.x matches with Character.toLowerCase
// per code point rather than String.toLowerCase, whose final-sigma and dotted-I rules would differ.
func adoptionFloorKey(root string) string {
	absolute, err := filepath.Abs(root)
	if err != nil {
		absolute = filepath.Clean(root)
	}
	return strings.ToLower(strings.TrimRight(strings.ReplaceAll(absolute, "/", `\`), `\`))
}

// adoptionFloor is one root's floor. The zero value admits nothing.
type adoptionFloor struct {
	fromMs int64
	set    bool
}

// admits reports whether a file last modified at modifiedMs may be adopted or linked.
func (f adoptionFloor) admits(modifiedMs int64) bool {
	return f.set && modifiedMs >= f.fromMs
}

// adoptionFloors is one scan's view of the floors file. Nil floors admit nothing: a scan that
// couldn't save its floors adopts nothing at all, the safe side in every case. Nor does the held root,
// a video folder a pathless recording is still journaled for.
type adoptionFloors struct {
	floors map[string]int64
	held   string
}

func (f adoptionFloors) of(root string) adoptionFloor {
	if f.floors == nil {
		return adoptionFloor{}
	}
	key := adoptionFloorKey(root)
	if f.held != "" && key == f.held {
		return adoptionFloor{}
	}
	from, ok := f.floors[key]
	return adoptionFloor{fromMs: from, set: ok}
}

func hasNoPath(session store.Session) bool {
	return strings.TrimSpace(session.VideoPath) == ""
}

// noteJournalEvidence keeps, from the unfinished sessions about to be recovered, the earliest time a
// pathless one can link a file from: its record start less the link window's grace.
func (r *Recovery) noteJournalEvidence(unfinished []store.Session) {
	for _, session := range unfinished {
		if !hasNoPath(session) || session.RecordStartedWallMs <= 0 {
			continue
		}
		from := session.RecordStartedWallMs - linkWindowGraceMS
		if !r.journalEvidence || from < r.journalFromMs {
			r.journalFromMs, r.journalEvidence = from, true
		}
	}
}

// linkFloor is the floor a link to a crashed recording in videoDir is held to: the folder's own, or
// earlier when the folder got its floor in this boot while the journal held a pathless recording that
// started before it. Only the link may use it.
func (r *Recovery) linkFloor(videoDir string, stored adoptionFloor) adoptionFloor {
	if !stored.set || !r.journalEvidence || r.journalFromMs >= stored.fromMs ||
		!r.flooredThisBoot[adoptionFloorKey(videoDir)] {
		return stored
	}
	return adoptionFloor{fromMs: r.journalFromMs, set: true}
}

// linkPlan is the journal's recovery's one read of the video folder, which every link this boot works
// from: a second look could find a drive back that the first missed.
type linkPlan struct {
	dir string
	// unreadable says a video folder is set and couldn't be listed, so the recordings with no path
	// wait in the journal for a boot that can list it.
	unreadable bool
	files      []recorderFile
	// floor is what the links are held to: the folder's stored floor, or the first floor this boot
	// would give it, reached back by linkFloor. It is never saved from here.
	floor adoptionFloor
}

// planLink reads the video folder for the pathless sessions about to be recovered, before any of
// them is linked, and saves nothing (see the notes at the top).
func (r *Recovery) planLink(unfinished []store.Session) {
	if !slices.ContainsFunc(unfinished, hasNoPath) {
		return
	}
	videoDir := r.settings.Get().VideoDir
	r.link = linkPlan{dir: videoDir}
	if strings.TrimSpace(videoDir) == "" {
		return // no folder to wait for, and none to link from
	}
	files, err := recorderFiles(videoDir)
	if err != nil {
		r.link.unreadable = true
		r.log.Warn("fsm: could not read the video folder for crashed recordings' files", "dir", videoDir, "err", err)
		return
	}
	r.link.files = files
	if strings.TrimSpace(r.dataDir) == "" {
		r.log.Warn("fsm: no data folder to keep orphan adoption floors in, linking no orphan recordings")
		return
	}
	path := filepath.Join(r.dataDir, adoptionFloorsFile)
	floors, err := readAdoptionFloors(path)
	if err != nil {
		r.log.Warn("fsm: could not read the orphan adoption floors, the video folder's floor starts again from now", "path", path, "err", err)
		floors = map[string]int64{}
	}
	key := adoptionFloorKey(videoDir)
	if from, ok := floors[key]; ok {
		r.link.floor = adoptionFloor{fromMs: from, set: true}
		return
	}
	if r.flooredThisBoot == nil {
		r.flooredThisBoot = map[string]bool{}
	}
	r.flooredThisBoot[key] = true
	r.link.floor = r.linkFloor(videoDir, adoptionFloor{fromMs: firstFloor(r.now(), files), set: true})
}

// holdVideoFloor keeps the planned video folder from getting a new floor, and from adopting anything,
// for the rest of this boot: a pathless recording is still journaled for it.
func (r *Recovery) holdVideoFloor() {
	if strings.TrimSpace(r.link.dir) != "" {
		r.heldVideoKey = adoptionFloorKey(r.link.dir)
	}
}

// adoptionFloors gives every root that has no floor and can be read one (firstFloor), and makes that
// durable before returning, so no file is adopted against a floor a crash could lose. A root it can't
// read keeps the floor it has, or gets none yet, and so does the held video folder. The roots it
// floors are remembered for linkFloor. everyRoot says these are all the folders the scans read, so
// the floor of any other folder is dropped; a scan of part of them must leave the others alone.
func (r *Recovery) adoptionFloors(videoDir string, archives []string, everyRoot bool) adoptionFloors {
	startMs := r.now()
	roots := append([]string{videoDir}, archives...)
	if strings.TrimSpace(r.dataDir) == "" {
		r.log.Warn("fsm: no data folder to keep orphan adoption floors in, adopting no orphan recordings")
		return adoptionFloors{}
	}
	path := filepath.Join(r.dataDir, adoptionFloorsFile)
	floors, err := readAdoptionFloors(path)
	changed := false
	if err != nil {
		r.log.Warn("fsm: could not read the orphan adoption floors, every folder's floor starts again from now", "path", path, "err", err)
		floors, changed = map[string]int64{}, true
	}
	current := map[string]struct{}{}
	var floored []string
	for _, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		key := adoptionFloorKey(root)
		current[key] = struct{}{}
		if _, ok := floors[key]; ok {
			continue
		}
		if key == r.heldVideoKey {
			r.log.Info("fsm: not giving the video folder its first orphan adoption floor yet, a crashed recording whose file it may hold is still journaled", "dir", root)
			continue
		}
		held, err := recorderFiles(root)
		if err != nil {
			r.log.Info("fsm: can't read this folder now, it gets its orphan adoption floor on a boot that can", "dir", root, "err", err)
			continue
		}
		from := firstFloor(startMs, held)
		floors[key] = from
		floored = append(floored, key)
		changed = true
		r.log.Info("fsm: only recordings written to this folder from its floor on can be adopted as orphans", "dir", root, "floor_ms", from)
	}
	if everyRoot {
		for key := range floors {
			if _, ok := current[key]; !ok {
				delete(floors, key)
				changed = true
				r.log.Info("fsm: dropped the orphan adoption floor of a folder that is no longer recorded or archived to", "key", key)
			}
		}
	}
	if changed {
		if err := writeAdoptionFloors(path, floors); err != nil {
			r.log.Warn("fsm: could not save the orphan adoption floors, adopting no orphan recordings this time", "path", path, "err", err)
			return adoptionFloors{}
		}
	}
	if len(floored) > 0 {
		if r.flooredThisBoot == nil {
			r.flooredThisBoot = map[string]bool{}
		}
		for _, key := range floored {
			r.flooredThisBoot[key] = true
		}
	}
	return adoptionFloors{floors: floors, held: r.heldVideoKey}
}

// recorderFile is a recorder-named recording directly in a root, with its modification time.
type recorderFile struct {
	path       string
	modifiedMs int64
}

// recorderFiles lists the regular files directly in dir that this recorder could have written: the
// ones a new root's first floor is kept after, and the ones a crashed recording's link chooses from.
// An error means dir can't be read now.
func recorderFiles(dir string) ([]recorderFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []recorderFile
	for _, entry := range entries {
		if !isRecordingFile(entry.Name()) || !hasRecorderProvenance(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, recorderFile{path: path, modifiedMs: info.ModTime().UnixMilli()})
	}
	return files, nil
}

// firstFloor is a root's first floor: the scan's start, or 1 ms after the newest of held when that is
// later, so nothing the root already held passes even when this scan's clock is far behind theirs.
// 0.1.x takes the same floor from the same files.
func firstFloor(startMs int64, held []recorderFile) int64 {
	from := startMs
	for _, file := range held {
		if file.modifiedMs == math.MaxInt64 {
			return math.MaxInt64
		}
		from = max(from, file.modifiedMs+1)
	}
	return from
}

// readAdoptionFloors returns no floors for a missing file, and an error for one that doesn't hold
// exactly {"version":1,"floors":{"<key>":<epoch ms>,...}}: an integer version of 1 and a floors
// object of integers, keys matched case-sensitively as 0.1.x's Jackson does.
func readAdoptionFloors(path string) (map[string]int64, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]int64{}, nil
	}
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(content, &top); err != nil {
		return nil, err
	}
	var version int
	if err := json.Unmarshal(top["version"], &version); err != nil {
		return nil, fmt.Errorf("version: %w", err)
	}
	if version != adoptionFloorsVersion {
		return nil, fmt.Errorf("version %d, want %d", version, adoptionFloorsVersion)
	}
	var stored map[string]*int64
	if err := json.Unmarshal(top["floors"], &stored); err != nil {
		return nil, fmt.Errorf("floors: %w", err)
	}
	if stored == nil {
		return nil, errors.New("floors is not an object")
	}
	floors := make(map[string]int64, len(stored))
	for key, from := range stored {
		if from == nil {
			return nil, fmt.Errorf("floor for %q is null", key)
		}
		floors[key] = *from
	}
	return floors, nil
}

// writeAdoptionFloors replaces the file through a temp file and a rename, so a crash leaves the old
// floors or the new ones, never a torn file.
func writeAdoptionFloors(path string, floors map[string]int64) error {
	content, err := json.MarshalIndent(struct {
		Version int              `json:"version"`
		Floors  map[string]int64 `json:"floors"`
	}{adoptionFloorsVersion, floors}, "", "  ")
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
