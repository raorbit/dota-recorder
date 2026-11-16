package fsm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

const (
	// linkWindowGraceMS is the slack on a session's bounds when linking its file by modification time.
	linkWindowGraceMS = 5 * 60_000

	// quiescenceMS guards orphan adoption. Recovery runs alongside GSI ingest and the OBS loop, so a
	// recording can arm mid-scan, and OBS reveals the path only at stop, which makes that live file
	// look unreferenced. A file being written has a fresh modification time and a real orphan doesn't.
	quiescenceMS = 2 * 60_000
)

// recorderBasename matches what this recorder writes, the only names the orphan scan may adopt. OBS's
// default %CCYY-%MM-%DD %hh-%mm-%ss, with " (N)" on a collision; the archiver's "<matchId>-" prefix;
// and the clip renderer's names. Anything else is the user's own file, and adopting it would hand it
// to retention's oldest-first delete. The OBS name is also what the user's own OBS writes, so a name
// alone isn't provenance: adoption is also held to its folder's floor (adoption_floors.go).
var recorderBasename = regexp.MustCompile(
	`^(?:(?:\d+-)?\d{4}-\d{2}-\d{2} \d{2}-\d{2}-\d{2}(?: \(\d+\))?\.(?:mp4|mkv|mov)|(?:clip-\d+-)?\d+-clip-\d+\.mp4)$`)

// recordingExtensions covers every container RecFormat2 can produce. It's a fixed list rather than
// the current setting, because the format may have changed since a crashed recording was written.
var recordingExtensions = []string{".mp4", ".mkv", ".mov"}

func hasRecorderProvenance(name string) bool {
	return recorderBasename.MatchString(name)
}

func isRecordingFile(name string) bool {
	lower := strings.ToLower(name)
	for _, extension := range recordingExtensions {
		if strings.HasSuffix(lower, extension) {
			return true
		}
	}
	return false
}

// RecoveryOptions wires a Recovery.
type RecoveryOptions struct {
	Store    *store.Store
	Settings *settings.Store
	Lock     sync.Locker // the storage maintenance lock shared with the retention passes
	Now      func() int64
	Logger   *slog.Logger
	// DataDir holds the orphan adoption floors. Blank adopts and links no orphan recordings.
	DataDir string
}

// Recovery reconciles what a crash left behind, at startup: every journaled recording becomes a match
// row, and stray recording files are adopted or re-linked.
type Recovery struct {
	store    *store.Store
	settings *settings.Store
	lock     sync.Locker
	now      func() int64
	log      *slog.Logger
	dataDir  string

	// bootWallMs is taken before GSI ingest or OBS can arm a recording. A file last modified at or
	// after it was written by this boot, so it can't belong to a pre-crash journal row.
	bootWallMs int64

	// journalFromMs is the earliest a pathless unfinished session can link a file from, when this
	// boot's journal had one: a video folder floored this boot links from no later (linkFloor).
	journalFromMs   int64
	journalEvidence bool

	// flooredThisBoot holds the keys of the roots this boot gave their first floor.
	flooredThisBoot map[string]bool

	// link is RecoverJournal's one read of the video folder, which every link works from (planLink).
	link linkPlan
	// heldVideoKey names the video folder a pathless recording is still journaled for once
	// RecoverJournal is done: it gets no new floor and adopts nothing this boot (holdVideoFloor).
	heldVideoKey string

	// adoptedHeldBefore is what AdoptedRowsHeldBefore reports. Atomic, since retention reads it from
	// its own goroutines.
	adoptedHeldBefore atomic.Int64
}

// NewRecovery returns a Recovery. Build it before the GSI listener opens.
func NewRecovery(opts RecoveryOptions) *Recovery {
	r := &Recovery{
		store:      opts.Store,
		settings:   opts.Settings,
		lock:       opts.Lock,
		now:        opts.Now,
		log:        opts.Logger,
		dataDir:    opts.DataDir,
		bootWallMs: opts.Now(),
	}
	r.holdAdoptedRowsUntilReleased()
	return r
}

// RecoverJournal finalizes what a previous run left unfinished. Call it before the GSI listener opens,
// and before ReconcileFolders so a session claims its own file first: a row can't be told apart from
// the one a live recording just opened, so this must never overlap a recording.
func (r *Recovery) RecoverJournal(ctx context.Context) {
	r.lock.Lock()
	defer r.lock.Unlock()

	unfinished, err := r.store.FindUnfinished(ctx)
	if err != nil {
		r.log.Error("fsm: could not read the recording journal", "err", err)
		return
	}
	if len(unfinished) > 0 {
		r.log.Warn("fsm: recovering unfinished recording sessions", "count", len(unfinished))
	}
	// Before the first link, which the plan's floor holds to.
	r.noteJournalEvidence(unfinished)
	r.planLink(unfinished)
	for _, session := range unfinished {
		if hasNoPath(session) && r.link.unreadable {
			// Recovered now, it would be committed without its file and its journal deleted, and the
			// file split off later into a row of its own, or left out for good.
			r.log.Warn("fsm: leaving a recording session in the journal for a boot that can read its folder", "session", session.SessionID, "dir", r.link.dir)
			r.holdVideoFloor()
			continue
		}
		if err := r.recover(ctx, session); err != nil {
			r.log.Error("fsm: could not recover a recording session", "session", session.SessionID, "err", err)
			if hasNoPath(session) {
				r.holdVideoFloor()
			}
		}
	}
}

// ReconcileFolders adopts the recordings no row refers to. It only reads directories, which can hang on
// an offline drive, so it runs alongside ingest rather than holding up startup. It holds the maintenance
// lock throughout, or a mid-move archive copy, not yet in any row, would read as unreferenced residue
// and be deleted just before the row is repointed at it.
func (r *Recovery) ReconcileFolders(ctx context.Context) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.releaseRowsAdoptedBeforeTheFloors(ctx)
	r.reconcileOrphanVods(ctx)
}

func (r *Recovery) recover(ctx context.Context, session store.Session) error {
	events, err := r.store.FindEvents(ctx, session.SessionID)
	if err != nil {
		return err
	}
	recoveredAt := r.now()
	// From the confirmed start to the last journal update.
	elapsedMs := max(0, session.UpdatedAt-session.RecordConfirmedWallMs)
	durationS := int(elapsedMs / 1000)
	// Only the stored duration is floored, as in finalize.
	durationClampS := float64(elapsedMs) / 1000

	videoPath := session.VideoPath
	if strings.TrimSpace(videoPath) == "" {
		// OBS reveals the path only on StopRecord, so a crash leaves none. Claim the leftover file for
		// this match rather than letting the orphan scan import it as a detached row.
		videoPath = r.linkOrphanVideo(ctx, session)
	}
	fileSize := fileSizeOrNil(videoPath, r.log)

	updatedAt := session.UpdatedAt
	started := session.RecordStartedWallMs
	return r.store.InTx(ctx, func(tx *store.Tx) error {
		// Its own row even when the Dota match already has one: finalize deletes a journal in the same
		// transaction as its insert, so a stranded one always holds footage no other row does.
		matchID, err := tx.InsertMatch(ctx, store.NewMatch{
			DotaMatchID:         session.DotaMatchID,
			RecordKind:          "match",
			EnrichmentState:     "pending",
			Hero:                session.Hero,
			Kills:               session.Kills,
			Deaths:              session.Deaths,
			Assists:             session.Assists,
			DurationS:           &durationS,
			PlayedAt:            &updatedAt,
			VideoPath:           videoPath,
			ThumbPath:           session.ThumbPath,
			FileSizeBytes:       fileSize,
			CreatedAt:           recoveredAt,
			RecordStartedWallMs: &started,
		})
		if err != nil {
			return err
		}
		if err := r.recoverMarkers(ctx, tx, matchID, events, durationClampS); err != nil {
			return err
		}
		if err := recoverPauses(ctx, tx, matchID, events, session.UpdatedAt); err != nil {
			return err
		}
		if _, err := tx.DeleteSession(ctx, session.SessionID); err != nil {
			return err
		}
		r.log.Info("fsm: recovered a recording session", "session", session.SessionID, "match_row", matchID, "events", len(events))
		return nil
	})
}

func (r *Recovery) recoverMarkers(ctx context.Context, tx *store.Tx, matchID int64, events []store.EventRow, durationClampS float64) error {
	for _, event := range events {
		if event.Type != "marker" {
			continue
		}
		marker, ok := r.parseMarker(event)
		if !ok || strings.TrimSpace(marker.Type) == "" {
			continue
		}
		offset := max(0, min(marker.VideoOffsetS, durationClampS))
		if _, err := tx.InsertMarker(ctx, matchID, marker.Type, offset, marker.GameClock, marker.Label, marker.Source); err != nil {
			return err
		}
	}
	return nil
}

func recoverPauses(ctx context.Context, tx *store.Tx, matchID int64, events []store.EventRow, fallbackEndWall int64) error {
	var openStart *int64
	for _, event := range events {
		switch {
		case event.Type == "pause_open":
			start := event.WallMs
			openStart = &start
		case event.Type == "pause_close" && openStart != nil:
			end := max(*openStart, event.WallMs)
			if _, err := tx.InsertPause(ctx, matchID, *openStart, &end); err != nil {
				return err
			}
			openStart = nil
		}
	}
	if openStart != nil {
		end := max(*openStart, fallbackEndWall)
		if _, err := tx.InsertPause(ctx, matchID, *openStart, &end); err != nil {
			return err
		}
	}
	return nil
}

// parseMarker reads a journaled marker field by field, because an absent gameClock falls back to the
// journal event's own clock rather than becoming null, and a missing offset defaults to zero.
func (r *Recovery) parseMarker(event store.EventRow) (PendingMarker, bool) {
	if strings.TrimSpace(event.PayloadJSON) == "" {
		return PendingMarker{}, false
	}
	decoder := json.NewDecoder(strings.NewReader(event.PayloadJSON))
	decoder.UseNumber()
	var node map[string]any
	if err := decoder.Decode(&node); err != nil {
		r.log.Warn("fsm: skipping a malformed journaled marker", "event", event.ID, "err", err)
		return PendingMarker{}, false
	}
	marker := PendingMarker{
		Type:         asText(node["type"]),
		VideoOffsetS: asFloat(node["videoOffsetS"]),
		GameClock:    event.GameClock,
		Label:        asText(node["label"]),
		Source:       asText(node["source"]),
	}
	if value, present := node["gameClock"]; present && value != nil {
		clock := int(asFloat(value))
		marker.GameClock = &clock
	}
	return marker, true
}

func asText(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	return ""
}

func asFloat(value any) float64 {
	switch v := value.(type) {
	case json.Number:
		parsed, _ := v.Float64()
		return parsed
	case string:
		parsed, _ := strconv.ParseFloat(v, 64)
		return parsed
	}
	return 0
}

func (r *Recovery) reconcileOrphanVods(ctx context.Context) {
	referenced, err := r.referencedVideoPaths(ctx)
	if err != nil {
		r.log.Warn("fsm: could not list referenced recordings, skipping the orphan scan", "err", err)
		return
	}
	config := r.settings.Get()
	var archives []string
	for _, location := range config.StorageLocations {
		archives = append(archives, location.Path)
	}
	// Before anything is adopted, so a root new to this scan adopts nothing it already held. These are
	// all the roots, so a folder that has stopped being one loses its floor here.
	floors := r.adoptionFloors(config.VideoDir, archives, true)
	// Active drive: an unreferenced recording is a crash that lost its journaled path. Its OBS name
	// carries no match id, so it's adopted as a standalone row.
	videoFloor := floors.of(config.VideoDir)
	// First, though, it may be a source the archiver failed to delete (settleOrImport).
	r.scanOrphans(config.VideoDir, referenced, r.settleOrImport(ctx, config.VideoDir, videoFloor))
	// Archive drives: an unreferenced recording is the residue of an interrupted move, and its
	// "<matchId>-" name recovers the original row rather than splitting off a duplicate.
	for _, location := range config.StorageLocations {
		if strings.TrimSpace(location.Path) == "" {
			continue
		}
		archiveFloor := floors.of(location.Path)
		r.scanOrphans(location.Path, referenced, func(path string) { r.recoverArchiveLeftover(ctx, path, archiveFloor) })
	}
}

// scanOrphans hands each unreferenced recording file in dir to handler. A missing or unplugged drive
// must never abort startup, or stop the other drives being scanned.
func (r *Recovery) scanOrphans(dir string, referenced map[string]struct{}, handler func(string)) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !os.IsNotExist(err) {
			r.log.Warn("fsm: could not scan for orphan recordings", "dir", dir, "err", err)
		}
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !isRegularFile(path) || !isRecordingFile(entry.Name()) {
			continue
		}
		if _, known := referenced[settings.NormalizePath(path)]; known {
			continue
		}
		handler(path)
	}
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func (r *Recovery) referencedVideoPaths(ctx context.Context) (map[string]struct{}, error) {
	referenced := map[string]struct{}{}
	add := func(path string) {
		if strings.TrimSpace(path) != "" {
			referenced[settings.NormalizePath(path)] = struct{}{}
		}
	}
	matches, err := r.store.FindAllMatches(ctx)
	if err != nil {
		return nil, err
	}
	for _, match := range matches {
		add(match.VideoPath)
	}
	sessions, err := r.store.FindUnfinished(ctx)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		add(session.VideoPath)
	}
	// An archived clip sits in the archive root beside match recordings. Without this it would be
	// adopted as a bogus match and retention could delete it out from under its clip row.
	clips, err := r.store.FindAllClips(ctx)
	if err != nil {
		return nil, err
	}
	for _, clip := range clips {
		add(clip.VideoPath)
	}
	return referenced, nil
}

// recoverArchiveLeftover handles an unreferenced file on an archive drive: re-link it if its row lost
// its file, delete it if the row is intact and this is provably the same bytes, and otherwise fall
// back to the provenance-gated import. Only that import is held to the floor: the re-link and the
// delete need the file to carry its row's id and basename and match its size, which a user's file
// doesn't, and a renamed file keeps its recording's modification time, which can predate the floor.
func (r *Recovery) recoverArchiveLeftover(ctx context.Context, path string, floor adoptionFloor) {
	name := filepath.Base(path)
	if clipID, ok := leadingClipID(name); ok && r.recoverArchivedClipLeftover(ctx, path, clipID) {
		return
	}
	if matchID, ok := leadingMatchID(name); ok {
		row, err := r.store.FindMatch(ctx, matchID)
		if err == nil {
			if r.settleMatchLeftover(ctx, path, matchID, row) {
				return
			}
		} else if err != store.ErrNotFound {
			r.log.Warn("fsm: could not look up an archive leftover's match", "path", path, "err", err)
			return
		}
	}
	r.importOrphanVod(ctx, path, floor)
}

// settleMatchLeftover reports whether it fully handled the file.
func (r *Recovery) settleMatchLeftover(ctx context.Context, path string, matchID int64, row store.Match) bool {
	prefix := strconv.FormatInt(matchID, 10) + "-"
	owner := "match " + strconv.FormatInt(matchID, 10)
	if videoFileMissing(row.VideoPath) {
		// Only what is provably its own relocated copy. A bare numeric prefix would let a user-placed
		// "12-family.mp4" become match 12's video and so become deletable.
		if !r.isAttributableToLostVideo(path, prefix, row.VideoPath, row.FileSizeBytes, owner) {
			r.log.Warn("fsm: an archive file shares a match's id prefix but isn't its missing video; not re-linking", "path", path, "match", matchID)
			return false
		}
		thumb := recoverArchivedThumb(filepath.Dir(path), prefix, row.ThumbPath)
		if _, err := r.store.UpdateVideoPath(ctx, matchID, path, thumb); err != nil {
			r.log.Warn("fsm: could not re-link an archive recording", "path", path, "match", matchID, "err", err)
			return true
		}
		r.log.Warn("fsm: re-linked a stranded archive recording (interrupted move)", "path", path, "match", matchID)
		return true
	}
	if !r.isGenuineMoveResidue(path, prefix, row.VideoPath, owner) {
		r.log.Warn("fsm: an archive file shares a match's id prefix but isn't its move residue; not deleting", "path", path, "match", matchID)
		return false
	}
	r.deleteQuietly(path)
	r.log.Warn("fsm: removed a redundant archive move leftover", "path", path, "match", matchID)
	return true
}

// recoverArchivedClipLeftover is the clip equivalent, and reports whether it fully handled the file.
func (r *Recovery) recoverArchivedClipLeftover(ctx context.Context, path string, clipID int64) bool {
	row, err := r.store.FindClip(ctx, clipID)
	if err == store.ErrNotFound {
		return false
	}
	if err != nil {
		r.log.Warn("fsm: could not look up an archive leftover's clip", "path", path, "err", err)
		return false
	}
	prefix := fmt.Sprintf("clip-%d-", clipID)
	owner := fmt.Sprintf("clip %d", clipID)
	if videoFileMissing(row.VideoPath) {
		if !r.isAttributableToLostVideo(path, prefix, row.VideoPath, row.FileSizeBytes, owner) {
			r.log.Warn("fsm: an archive file shares a clip's id prefix but isn't its missing video; not re-linking", "path", path, "clip", clipID)
			return false
		}
		thumb := recoverArchivedThumb(filepath.Dir(path), prefix, row.ThumbPath)
		if err := r.store.UpdateClipVideoPath(ctx, clipID, path, thumb); err != nil {
			r.log.Warn("fsm: could not re-link an archive clip", "path", path, "clip", clipID, "err", err)
			return true
		}
		r.log.Warn("fsm: re-linked a stranded archive clip (interrupted move)", "path", path, "clip", clipID)
		return true
	}
	if r.isGenuineMoveResidue(path, prefix, row.VideoPath, owner) {
		r.deleteQuietly(path)
		r.log.Warn("fsm: removed a redundant archive clip leftover", "path", path, "clip", clipID)
		return true
	}
	r.log.Warn("fsm: an archive file shares a clip's id prefix but isn't its move residue; importing rather than deleting", "path", path, "clip", clipID)
	return false
}

// isGenuineMoveResidue requires both of what the archiver guarantees: it named the file
// <prefix><original name>, and a copy's size equals its source's. A coincidental prefix collision
// fails one and is left alone rather than destroyed.
func (r *Recovery) isGenuineMoveResidue(path, prefix, rowVideoPath, owner string) bool {
	remainder, ok := leftoverRemainder(filepath.Base(path), prefix)
	if !ok || strings.TrimSpace(rowVideoPath) == "" || remainder != filepath.Base(rowVideoPath) {
		return false
	}
	leftover, err := os.Stat(path)
	if err == nil {
		var source os.FileInfo
		if source, err = os.Stat(rowVideoPath); err == nil {
			return leftover.Size() == source.Size()
		}
	}
	r.log.Warn("fsm: could not compare an archive leftover's size", "path", path, "owner", owner, "err", err)
	return false
}

// isAttributableToLostVideo is the re-link version: the row's file is gone, so its stored fields
// stand in for it. A row with no recorded name can never attribute a file. While the folder the row's
// file was in can't be reached (its drive unplugged, say), the copy must also not end in zeros: every
// 0.1.x archiver up to 0.1.20 wrote its copy straight under the final "<id>-name" with CopyFileEx,
// which sizes the file to full length before it writes to it, so a copy cut short there is full size
// with a zeroed tail, and the row waits for its own file to come back. A recording an OS crash cut
// short can end in zeros too, and with the original out of reach the two can't be told apart. Once
// that folder is there without the file, the file is gone for good, and this is the row's recording
// either way, whole or not.
func (r *Recovery) isAttributableToLostVideo(path, prefix, rowVideoPath string, storedSize *int64, owner string) bool {
	remainder, ok := leftoverRemainder(filepath.Base(path), prefix)
	if !ok || strings.TrimSpace(rowVideoPath) == "" || remainder != filepath.Base(rowVideoPath) {
		return false
	}
	// With no recorded size to compare, the basename match and the file's end are all that's left.
	if storedSize != nil {
		info, err := os.Stat(path)
		if err != nil {
			r.log.Warn("fsm: could not stat an archive leftover", "path", path, "owner", owner, "err", err)
			return false
		}
		if info.Size() != *storedSize {
			return false
		}
	}
	return folderReachable(rowVideoPath) || endsInData(path)
}

// folderReachable reports whether the folder path is in is there: then a missing file was deleted or
// moved off it, not left on a drive that is unplugged. The sweeper tells the two apart the same way.
func folderReachable(path string) bool {
	parent := filepath.Dir(path)
	if parent == path || (parent == "." && !strings.ContainsAny(path, `\/`)) {
		return false
	}
	info, err := os.Stat(parent)
	return err == nil && info.IsDir()
}

// tailSampleBytes is how much of a copy's end endsInData reads, as 0.1.x does.
const tailSampleBytes = 64 * 1024

// endsInData reports whether the last 64 KiB of path hold a byte that isn't zero. A file that is
// empty or can't be read doesn't.
func endsInData(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false
	}
	at := max(0, info.Size()-tailSampleBytes)
	tail := make([]byte, info.Size()-at)
	n, err := file.ReadAt(tail, at)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	for _, b := range tail[:n] {
		if b != 0 {
			return true
		}
	}
	return false
}

func leftoverRemainder(name, prefix string) (string, bool) {
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) {
		return "", false
	}
	return name[len(prefix):], true
}

// leadingClipID parses the archiver's clip-<clipId>-... name.
func leadingClipID(name string) (int64, bool) {
	const prefix = "clip-"
	if !strings.HasPrefix(name, prefix) {
		return 0, false
	}
	return leadingNumber(name[len(prefix):])
}

// leadingMatchID parses the archiver's <matchId>-... prefix. It's only called for files under archive
// dirs, so an OBS name's leading year can't misfire.
func leadingMatchID(name string) (int64, bool) {
	return leadingNumber(name)
}

func leadingNumber(name string) (int64, bool) {
	dash := strings.IndexByte(name, '-')
	if dash <= 0 || dash == len(name)-1 {
		return 0, false
	}
	for i := range dash {
		if name[i] < '0' || name[i] > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(name[:dash], 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

func videoFileMissing(path string) bool {
	if strings.TrimSpace(path) == "" {
		return true
	}
	_, err := os.Stat(path)
	return err != nil
}

// recoverArchivedThumb finds the thumbnail the archiver moved alongside a recording, or returns the
// row's existing one so a re-link never blanks a thumbnail it couldn't improve on.
func recoverArchivedThumb(archiveDir, prefix, fallback string) string {
	thumbs := filepath.Join(archiveDir, "thumbs")
	entries, err := os.ReadDir(thumbs)
	if err != nil {
		return fallback
	}
	// ReadDir sorts by name, so a same-owner multiple match resolves deterministically. A ".partial" is
	// the archiver's copy still in flight, cut short if the app died mid-copy, so it is never the thumb.
	for _, entry := range entries {
		path := filepath.Join(thumbs, entry.Name())
		if strings.HasPrefix(entry.Name(), prefix) && !strings.HasSuffix(entry.Name(), ".partial") &&
			isRegularFile(path) {
			return path
		}
	}
	return fallback
}

func (r *Recovery) deleteQuietly(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		r.log.Warn("fsm: could not delete an archive move leftover", "path", path, "err", err)
	}
}

// linkOrphanVideo finds the leftover for a session that crashed before its path was journaled: the
// newest unreferenced recording modified within the session's window, in the plan's read of the video
// folder. Only one file is ever in flight, so the match is unambiguous. A link makes the file a
// match's video as surely as an import does, so it takes the same name gate and floor: a window of
// minutes can still hold the user's own recording. The floor is the plan's, which reaches back for a
// folder floored this boot (linkFloor), and needs no saving first (planLink).
func (r *Recovery) linkOrphanVideo(ctx context.Context, session store.Session) string {
	referenced, err := r.referencedVideoPaths(ctx)
	if err != nil {
		r.log.Warn("fsm: could not link an orphan recording", "session", session.SessionID, "err", err)
		return ""
	}
	from := session.RecordStartedWallMs - linkWindowGraceMS
	to := session.UpdatedAt + linkWindowGraceMS

	var best string
	var bestModified int64
	for _, file := range r.link.files {
		if _, known := referenced[settings.NormalizePath(file.path)]; known {
			continue
		}
		modified := file.modifiedMs
		if modified < from || modified > to || modified >= r.bootWallMs || !r.link.floor.admits(modified) {
			continue
		}
		if best == "" || modified > bestModified {
			best, bestModified = file.path, modified
		}
	}
	return best
}

func (r *Recovery) importOrphanVod(ctx context.Context, path string, floor adoptionFloor) {
	if !hasRecorderProvenance(filepath.Base(path)) {
		r.log.Debug("fsm: leaving an unreferenced file untouched (not a recorder-produced name)", "path", path)
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		r.log.Warn("fsm: could not import an orphan recording", "path", path, "err", err)
		return
	}
	if info.Size() <= 0 {
		return
	}
	playedAt := info.ModTime().UnixMilli()
	if !floor.admits(playedAt) {
		r.log.Debug("fsm: leaving an unreferenced file untouched (older than its folder's adoption floor)", "path", path)
		return
	}
	if r.now()-playedAt < quiescenceMS {
		r.log.Warn("fsm: skipping an orphan recording as too recent, it may be live", "path", path)
		return
	}
	size := info.Size()
	var id int64
	claimed := false
	// The scan's list of referenced files is read once, before a walk that can take minutes, and a
	// match that finalizes meanwhile points its row at its file without the maintenance lock. So the
	// file is checked again in the transaction that would import it, where no other write can land.
	err = r.store.InTx(ctx, func(tx *store.Tx) error {
		var err error
		if claimed, err = pathInUse(ctx, tx, path); err != nil || claimed {
			return err
		}
		id, err = tx.InsertMatch(ctx, store.NewMatch{
			RecordKind:      "match",
			EnrichmentState: "gsi_only",
			PlayedAt:        &playedAt,
			VideoPath:       path,
			FileSizeBytes:   &size,
			CreatedAt:       r.now(),
		})
		return err
	})
	if err != nil {
		r.log.Warn("fsm: could not import an orphan recording", "path", path, "err", err)
		return
	}
	if claimed {
		r.log.Info("fsm: leaving an orphan recording a row has claimed since the scan began", "path", path)
		return
	}
	r.log.Warn("fsm: imported an orphan recording", "path", path, "match_row", id)
}

// pathInUse reports whether a match row, a clip or a journaled recording holds path, as part of the
// transaction, comparing paths as the scan does.
func pathInUse(ctx context.Context, tx *store.Tx, path string) (bool, error) {
	paths, err := tx.VideoPathsInUse(ctx)
	if err != nil {
		return false, err
	}
	want := settings.NormalizePath(path)
	for _, held := range paths {
		if strings.TrimSpace(held) != "" && settings.NormalizePath(held) == want {
			return true, nil
		}
	}
	return false, nil
}
