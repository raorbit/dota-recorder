package fsm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

// archivedCopy is a match row's archived video or thumbnail, and that row.
type archivedCopy struct {
	rowID int64
	path  string
}

// archivedCopies indexes each match row's archived video and thumbnail by the name its source had (the
// archived name less the row's "<id>-"), and holds the thumbnails a row, clip or journaled session
// points at.
type archivedCopies struct {
	videos           map[string][]archivedCopy
	thumbs           map[string][]archivedCopy
	referencedThumbs map[string]struct{}
}

func (r *Recovery) readArchivedCopies(ctx context.Context) (archivedCopies, error) {
	index := archivedCopies{
		videos:           map[string][]archivedCopy{},
		thumbs:           map[string][]archivedCopy{},
		referencedThumbs: map[string]struct{}{},
	}
	reference := func(path string) {
		if strings.TrimSpace(path) != "" {
			index.referencedThumbs[settings.NormalizePath(path)] = struct{}{}
		}
	}
	matches, err := r.store.FindAllMatches(ctx)
	if err != nil {
		return archivedCopies{}, err
	}
	for _, match := range matches {
		indexArchivedCopy(index.videos, match.ID, match.VideoPath)
		indexArchivedCopy(index.thumbs, match.ID, match.ThumbPath)
		reference(match.ThumbPath)
	}
	clips, err := r.store.FindAllClips(ctx)
	if err != nil {
		return archivedCopies{}, err
	}
	for _, clip := range clips {
		reference(clip.ThumbPath)
	}
	sessions, err := r.store.FindUnfinished(ctx)
	if err != nil {
		return archivedCopies{}, err
	}
	for _, session := range sessions {
		reference(session.ThumbPath)
	}
	return index, nil
}

func indexArchivedCopy(index map[string][]archivedCopy, matchID int64, stored string) {
	if strings.TrimSpace(stored) == "" {
		return
	}
	original, ok := leftoverRemainder(filepath.Base(stored), strconv.FormatInt(matchID, 10)+"-")
	if ok {
		index[original] = append(index[original], archivedCopy{rowID: matchID, path: stored})
	}
}

// settleOrImport is the video folder scan's handler. The archiver copies a recording across drives,
// checks the copy's size, repoints the row at it and only then deletes the source, so a delete that
// failed (an antivirus scan, Explorer's thumbnailer or a player holding the file) leaves the source
// with no row. Imported, it would be a second row for the same recording, and a source from before
// the folder's floor would never be imported, counted or deleted at all. So each unreferenced
// recorder-named file is first settled as such a source (settleArchivedSource), and only a file that
// is no source is handed to the import. The archived thumbnails' sources in <videoDir>\thumbs are
// settled the same way first.
func (r *Recovery) settleOrImport(ctx context.Context, videoDir string, floor adoptionFloor) func(string) {
	copies, err := r.readArchivedCopies(ctx)
	if err != nil {
		r.log.Warn("fsm: could not list the archived copies, so no source the archiver left behind is settled this time", "err", err)
		return func(path string) { r.importOrphanVod(ctx, path, floor) }
	}
	r.settleArchivedThumbSources(videoDir, copies)
	return func(path string) {
		// The user's own file is never deleted, whatever copy shares its name and bytes.
		if hasRecorderProvenance(filepath.Base(path)) && r.settleArchivedSource(path, copies.videos) {
			return
		}
		r.importOrphanVod(ctx, path, floor)
	}
}

// settleArchivedSource settles file, unreferenced in the folder the archiver moves files off, when it
// is the source of a row's archived copy, and reports whether it did: then the caller leaves it alone.
// A file named as a row's archived copy is less its "<id>-", in another folder and of the same size is
// that copy's source, and then:
//
//   - when every such copy is whole, read end to end (judgeCopy), file is deleted whatever its age:
//     the attribution is exact, so it needs no adoption floor, which the source's original
//     modification time would fail. A delete that fails is tried again next boot;
//   - otherwise (a copy that lacks data file holds, a pair that differs where the copy holds data,
//     or one that can't be read, its drive unplugged, say) both stay as they are, with no new row.
//     The next boot looks again.
//
// When no copy has file's name, or each that has is in file's folder or of another size, file is no
// source and it reports false. It never moves a row.
func (r *Recovery) settleArchivedSource(file string, copiesByName map[string][]archivedCopy) bool {
	copies := copiesByName[filepath.Base(file)]
	if len(copies) == 0 {
		return false
	}
	folder := settings.NormalizePath(filepath.Dir(file))
	var whole, doubted *archivedCopy
	doubt := copyWhole
	for i := range copies {
		candidate := &copies[i]
		if settings.NormalizePath(filepath.Dir(candidate.path)) == folder {
			continue // a copy in the same folder is no archived copy
		}
		fileInfo, fileErr := os.Stat(file)
		copyInfo, copyErr := os.Stat(candidate.path)
		var verdict copyVerdict
		switch {
		case fileErr != nil || copyErr != nil:
			verdict = copyUnreadable
		case fileInfo.Size() != copyInfo.Size():
			continue // not its source
		default:
			verdict = judgeCopy(candidate.path, file)
		}
		if verdict == copyWhole {
			if whole == nil {
				whole = candidate
			}
			continue
		}
		doubted, doubt = candidate, verdict
	}
	if doubted != nil {
		r.log.Warn("fsm: leaving a file and the archived copy made from it as they are, with no new row; the next boot looks again",
			"path", file, "copy", doubted.path, "match", doubted.rowID, "reason", doubt.String())
		return true
	}
	if whole == nil {
		return false
	}
	if r.settings.Get().IsReadOnly(file) {
		r.log.Warn("fsm: leaving a source the archiver left behind, in a read-only folder", "path", file, "copy", whole.path)
		return true
	}
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		r.log.Warn("fsm: could not remove a source the archiver left behind; the next boot tries again",
			"path", file, "copy", whole.path, "err", err)
		return true
	}
	r.log.Warn("fsm: removed a source the archiver left behind, its archived copy is whole", "path", file, "copy", whole.path, "match", whole.rowID)
	return true
}

// settleArchivedThumbSources is settleArchivedSource for the thumbnails the archiver moves off
// <videoDir>\thumbs alongside their recordings, deleting each source after the same repoint. That
// folder is this recorder's own, so no name gate applies, and a thumbnail any row, clip or journaled
// session still shows is left alone.
func (r *Recovery) settleArchivedThumbSources(videoDir string, copies archivedCopies) {
	if strings.TrimSpace(videoDir) == "" || len(copies.thumbs) == 0 {
		return
	}
	thumbDir := filepath.Join(videoDir, "thumbs")
	entries, err := os.ReadDir(thumbDir)
	if err != nil {
		if !os.IsNotExist(err) {
			r.log.Warn("fsm: could not check the thumbnails for the archiver's left-behind sources", "dir", thumbDir, "err", err)
		}
		return
	}
	for _, entry := range entries {
		path := filepath.Join(thumbDir, entry.Name())
		if !isRegularFile(path) {
			continue
		}
		if _, shown := copies.referencedThumbs[settings.NormalizePath(path)]; shown {
			continue
		}
		r.settleArchivedSource(path, copies.thumbs)
	}
}
