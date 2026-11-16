package fsm

import (
	"context"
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
