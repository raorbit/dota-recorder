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
	importedMatchMessage = "recordings imported from another app's library are only played here, never changed. Delete them in that app."
	importedClipMessage  = "clips imported from another app's library are only played here, never changed. Delete them in that app."
)

// refuseImportedMatch is the answer to a delete of a recording that came with an imported library,
// and nil for a recording this app made.
func (s *Server) refuseImportedMatch(ctx context.Context, match store.Match) error {
	current := s.settings.Get()
	if len(current.ReadOnlyDirs) == 0 {
		return nil
	}
	imported := inReadOnly(current, match.VideoPath, match.ThumbPath)
	if !imported && strings.TrimSpace(match.VideoPath) == "" {
		all, err := s.store.FindAllMatches(ctx)
		if err != nil {
			return err
		}
		for _, other := range all {
			if other.ID > match.ID && inReadOnly(current, other.VideoPath, other.ThumbPath) {
				imported = true
				break
			}
		}
	}
	if !imported {
		return nil
	}
	return &apiError{status: http.StatusConflict, message: importedMatchMessage}
}

// refuseImportedClip is refuseImportedMatch for a clip.
func (s *Server) refuseImportedClip(ctx context.Context, clip store.Clip) error {
	current := s.settings.Get()
	if len(current.ReadOnlyDirs) == 0 {
		return nil
	}
	imported := inReadOnly(current, clip.VideoPath, clip.ThumbPath)
	if !imported && strings.TrimSpace(clip.VideoPath) == "" {
		all, err := s.store.FindAllClips(ctx)
		if err != nil {
			return err
		}
		for _, other := range all {
			if other.ID > clip.ID && inReadOnly(current, other.VideoPath, other.ThumbPath) {
				imported = true
				break
			}
		}
	}
	if !imported {
		return nil
	}
	return &apiError{status: http.StatusConflict, message: importedClipMessage}
}

// inReadOnly reports whether one of a row's files lies in a read-only folder, which only a row that
// came with the import has.
//
// A row with no file has nothing to tell by, so the two functions above go by its id: the import
// copies rows under their own ids, and SQLite gives a row stored later an id above every row there
// is. So a row below an imported one came with the import too, and a row this app made is never
// below one. The rule can only miss rows without a file that were the last of the other app's
// library, or that outlived every imported row with one.
func inReadOnly(current *settings.Settings, paths ...string) bool {
	for _, path := range paths {
		if current.IsReadOnly(path) {
			return true
		}
	}
	return false
}
