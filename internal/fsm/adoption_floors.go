package fsm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

// The orphan scan's basename gate can't tell this recorder's files from the user's: OBS writes its
// default "%CCYY-%MM-%DD %hh-%mm-%ss" names whoever drives it, so a recording or archive folder chosen
// where the user's own OBS saves (Videos, say) is full of names that pass. An adopted file becomes a
// match row, and retention then deletes it (no recycle bin) or moves it to an archive drive. So each
// root also has an adoption floor, the time from which its files may be adopted: a root gets one the
// first time a scan reads it, and nothing modified before it is ever adopted or linked. A boot scan
// that no longer reads a folder drops its floor, so a folder chosen again, or an archive drive added
// back, starts from a new floor: what it gained while it wasn't ours is never adopted. A drive that is
// configured but unplugged is still a root and keeps its floor. Only a boot sees the roots, so a folder
// left and chosen again within one run keeps its old floor.
//
// The cost is lopsided on purpose. An orphan the floor turns away only stays on disk, where the user
// can still find it; adopting the user's file hands it to deletion. So an upgraded install never
// adopts what predates the upgrade, a newly chosen folder never adopts what it already held, and when
// the floors can't be read they start again from now. A floor is set at the first boot scan after a
// folder is chosen, not when it's chosen, so a crash orphan written there before that boot stays on
// disk too. What's left: a personal OBS recording made into the same folder after its floor, with
// OBS's default name, is still adopted.
//
// One exception, for the video folder only. When it gets its first floor in a boot that recovers an
// unfinished recording with no journaled path (the upgrade boot after a crash mid-match, say), the
// floor starts at the earliest such recording's start, less the link window's grace, rather than at
// the scan: the journal is evidence this app was recording there from then, and a floor at the scan
// would turn away the very file the journal is about to claim, on this boot and every later one. An
// existing floor is never lowered, and archive drives aren't recorded into, so their first floor is
// always the scan's.
//
// The floors live in their own file in the data folder, never in settings.json: each app's settings
// loader is shared ground with the other app, and 0.1.x rejects a key it doesn't know. 0.1.x keeps
// the same file in the same format, so once the cut-over points this app at 0.1.x's data folder, the
// floors 0.1.x set still hold.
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
// couldn't save its floors adopts nothing at all, the safe side in every case.
type adoptionFloors struct {
	floors map[string]int64
}

func (f adoptionFloors) of(root string) adoptionFloor {
	if f.floors == nil {
		return adoptionFloor{}
	}
	from, ok := f.floors[adoptionFloorKey(root)]
	return adoptionFloor{fromMs: from, set: ok}
}

// noteJournalEvidence keeps, from the unfinished sessions about to be recovered, the earliest time a
// pathless one can link a file from: its record start less the link window's grace.
func (r *Recovery) noteJournalEvidence(unfinished []store.Session) {
	for _, session := range unfinished {
		if strings.TrimSpace(session.VideoPath) != "" || session.RecordStartedWallMs <= 0 {
			continue
		}
		from := session.RecordStartedWallMs - linkWindowGraceMS
		if !r.journalEvidence || from < r.journalFromMs {
			r.journalFromMs, r.journalEvidence = from, true
		}
	}
}

// firstVideoFloor is the floor a video folder with none gets: the scan's start, or earlier when a
// pathless journal shows this app was recording before it.
func (r *Recovery) firstVideoFloor(startMs int64) int64 {
	if r.journalEvidence && r.journalFromMs < startMs {
		return r.journalFromMs
	}
	return startMs
}

// adoptionFloors gives every root that has no floor one, at now for an archive and at
// firstVideoFloor for the video folder, and makes that durable before returning, so no file is
// adopted against a floor a crash could lose. everyRoot says these are all the folders the scans
// read, so the floor of any other folder is dropped; a scan of part of them, as the link is, must
// leave the others alone.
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
	for i, root := range roots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		key := adoptionFloorKey(root)
		current[key] = struct{}{}
		if _, ok := floors[key]; ok {
			continue
		}
		first := startMs
		if i == 0 {
			first = r.firstVideoFloor(startMs)
		}
		floors[key] = first
		changed = true
		r.log.Info("fsm: only recordings written to this folder from its floor on can be adopted as orphans", "dir", root, "floor_ms", first)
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
	return adoptionFloors{floors: floors}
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
