package bridge

import (
	"context"
	"net/http"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// A library imported from another app comes with read-only folders: that app still owns the files,
// so this one plays them and never deletes, moves or budgets them. A delete of such a recording used
// to take the row out of this library and leave the file. The window showed it as deleted, the file
// stayed on disk, and the other app's library still listed it, so it was back once the two libraries
// were one again. A delete this app can't carry out is refused instead, and changes nothing.
//
// The messages follow "The recording was not deleted: " or "3 of 5 clips were not deleted: " in the
// window's banner, so they read for one and for many.
const (
	importedMatchMessage = "recordings imported from another app's library can't be deleted here until this app takes that library over. Until then, delete them in that app."
	importedClipMessage  = "clips imported from another app's library can't be deleted here until this app takes that library over. Until then, delete them in that app."
)

// storedRow is what the rule needs of a recording or a clip.
type storedRow struct {
	id           int64
	video, thumb string
}

// refuseImportedMatch is the answer to a delete of a recording that came with an imported library,
// and nil for a recording this app made.
func (s *Server) refuseImportedMatch(ctx context.Context, match store.Match) error {
	imported, err := cameWithAnImport(s.settings.Get(), storedRow{match.ID, match.VideoPath, match.ThumbPath},
		func() ([]storedRow, error) {
			all, err := s.store.FindAllMatches(ctx)
			rows := make([]storedRow, len(all))
			for i, other := range all {
				rows[i] = storedRow{other.ID, other.VideoPath, other.ThumbPath}
			}
			return rows, err
		})
	if err != nil || !imported {
		return err
	}
	return &apiError{status: http.StatusConflict, message: importedMatchMessage}
}

// refuseImportedClip is refuseImportedMatch for a clip.
func (s *Server) refuseImportedClip(ctx context.Context, clip store.Clip) error {
	imported, err := cameWithAnImport(s.settings.Get(), storedRow{clip.ID, clip.VideoPath, clip.ThumbPath},
		func() ([]storedRow, error) {
			all, err := s.store.FindAllClips(ctx)
			rows := make([]storedRow, len(all))
			for i, other := range all {
				rows[i] = storedRow{other.ID, other.VideoPath, other.ThumbPath}
			}
			return rows, err
		})
	if err != nil || !imported {
		return err
	}
	return &apiError{status: http.StatusConflict, message: importedClipMessage}
}

// cameWithAnImport reports whether row came with a library imported from another app. others lists
// the rows of its table, and is only asked when the row's own files don't settle it.
//
// A row with a file in a read-only folder did: only the import brings those. A row whose video is in
// one of this app's own folders did not. Any other row has no video, or one outside every folder the
// settings name, which the other app's settings can leave out for an old recording. Its id decides:
// the import copies rows under their own ids, and SQLite gives a row stored later an id above every
// row there is, so a row below an imported one came with the import too, and a row this app made is
// never below one.
//
// The id can miss a row when no imported row above it has a file in a read-only folder: the last rows
// of the other app's library, if they have no file there. Such a row is deleted as it was before this
// rule. It never takes one of this app's rows for imported.
func cameWithAnImport(current *settings.Settings, row storedRow, others func() ([]storedRow, error)) (bool, error) {
	if len(current.ReadOnlyDirs) == 0 {
		return false, nil
	}
	if inReadOnly(current, row) {
		return true, nil
	}
	if isOwnFile(current, row.video) {
		return false, nil
	}
	all, err := others()
	if err != nil {
		return false, err
	}
	for _, other := range all {
		if other.id > row.id && inReadOnly(current, other) {
			return true, nil
		}
	}
	return false, nil
}

// inReadOnly reports whether one of a row's files lies in a read-only folder. A blank path is asked
// about nowhere: normalized, it is the working directory.
func inReadOnly(current *settings.Settings, row storedRow) bool {
	for _, path := range []string{row.video, row.thumb} {
		if strings.TrimSpace(path) != "" && current.IsReadOnly(path) {
			return true
		}
	}
	return false
}

// isOwnFile reports whether path is a file in one of the folders this app records or archives into,
// or did before a move.
func isOwnFile(current *settings.Settings, path string) bool {
	return strings.TrimSpace(path) != "" && settings.IsUnder(path, current.Roots()) && !current.IsReadOnly(path)
}
