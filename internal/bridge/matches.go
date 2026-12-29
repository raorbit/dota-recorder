package bridge

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// matchJSON is the row as the renderer reads it (MatchSummary in frontend/src/api/client.ts). Every
// nullable column is a pointer without omitempty, so the shape is stable and a NULL arrives as null.
type matchJSON struct {
	ID                  int64   `json:"id"`
	DotaMatchID         *int64  `json:"dotaMatchId"`
	RecordKind          string  `json:"recordKind"`
	EnrichmentState     string  `json:"enrichmentState"`
	Hero                *string `json:"hero"`
	Kills               *int    `json:"kills"`
	Deaths              *int    `json:"deaths"`
	Assists             *int    `json:"assists"`
	Gpm                 *int    `json:"gpm"`
	Xpm                 *int    `json:"xpm"`
	NetWorth            *int    `json:"netWorth"`
	LastHits            *int    `json:"lastHits"`
	Result              *string `json:"result"`
	LobbyType           *int    `json:"lobbyType"`
	GameMode            *int    `json:"gameMode"`
	RankTier            *int    `json:"rankTier"`
	MmrDelta            *int    `json:"mmrDelta"`
	DurationS           *int    `json:"durationS"`
	PlayedAt            *int64  `json:"playedAt"`
	VideoPath           *string `json:"videoPath"`
	ThumbPath           *string `json:"thumbPath"`
	FileSizeBytes       *int64  `json:"fileSizeBytes"`
	Starred             bool    `json:"starred"`
	CreatedAt           int64   `json:"createdAt"`
	RecordStartedWallMs *int64  `json:"recordStartedWallMs"`
}

func toMatchJSON(m store.Match) matchJSON {
	return matchJSON{
		ID:                  m.ID,
		DotaMatchID:         m.DotaMatchID,
		RecordKind:          m.RecordKind,
		EnrichmentState:     m.EnrichmentState,
		Hero:                nullable(m.Hero),
		Kills:               m.Kills,
		Deaths:              m.Deaths,
		Assists:             m.Assists,
		Gpm:                 m.Gpm,
		Xpm:                 m.Xpm,
		NetWorth:            m.NetWorth,
		LastHits:            m.LastHits,
		Result:              nullable(m.Result),
		LobbyType:           m.LobbyType,
		GameMode:            m.GameMode,
		RankTier:            m.RankTier,
		MmrDelta:            m.MmrDelta,
		DurationS:           m.DurationS,
		PlayedAt:            m.PlayedAt,
		VideoPath:           nullable(m.VideoPath),
		ThumbPath:           nullable(m.ThumbPath),
		FileSizeBytes:       m.FileSizeBytes,
		Starred:             m.Starred,
		CreatedAt:           m.CreatedAt,
		RecordStartedWallMs: m.RecordStartedWallMs,
	}
}

type markerJSON struct {
	ID           int64   `json:"id"`
	MatchID      int64   `json:"matchId"`
	Type         string  `json:"type"`
	VideoOffsetS float64 `json:"videoOffsetS"`
	GameClock    *int    `json:"gameClock"`
	Label        *string `json:"label"`
	Source       string  `json:"source"`
}

type pauseJSON struct {
	ID        int64  `json:"id"`
	MatchID   int64  `json:"matchId"`
	StartWall int64  `json:"startWall"`
	EndWall   *int64 `json:"endWall"`
}

// bucketCounts always carries all eight keys, so the sidebar needs no null checks.
type bucketCounts struct {
	Ranked       int `json:"ranked"`
	Unranked     int `json:"unranked"`
	Turbo        int `json:"turbo"`
	AbilityDraft int `json:"abilityDraft"`
	Event        int `json:"event"`
	Manual       int `json:"manual"`
	Clips        int `json:"clips"`
	Unsorted     int `json:"unsorted"`
}

func (s *Server) registerMatchRoutes() {
	s.route("GET /matches", s.listMatches)
	s.route("GET /matches/{id}", s.getMatch)
	s.route("PATCH /matches/{id}", s.patchMatch)
	s.route("DELETE /matches/{id}", s.deleteMatch)
	s.route("GET /matches/{id}/markers", s.listMarkers)
	s.route("GET /matches/{id}/pauses", s.listPauses)
	s.route("GET /matches/{id}/video/stream", s.streamMatch)
	s.route("GET /buckets/counts", s.getBucketCounts)
}

func (s *Server) listMatches(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	from, err := optionalInt64(r, "from")
	if err != nil {
		return err
	}
	to, err := optionalInt64(r, "to")
	if err != nil {
		return err
	}
	matches, err := s.store.FindMatches(r.Context(), store.MatchFilter{
		Bucket: query.Get("bucket"),
		Result: query.Get("result"),
		Query:  query.Get("q"),
		From:   from,
		To:     to,
	})
	if err != nil {
		return err
	}
	body := make([]matchJSON, 0, len(matches))
	for _, match := range matches {
		body = append(body, toMatchJSON(match))
	}
	return writeJSON(w, http.StatusOK, body)
}

// findMatch reads a row, turning an unknown id into a 404.
func (s *Server) findMatch(ctx context.Context, id int64) (store.Match, error) {
	match, err := s.store.FindMatch(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Match{}, notFound("No match %d", id)
	}
	return match, err
}

func (s *Server) getMatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	match, err := s.findMatch(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toMatchJSON(match))
}

func (s *Server) patchMatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var patch struct {
		Starred *bool `json:"starred"`
	}
	if err := decodeBody(w, r, &patch); err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	if patch.Starred != nil {
		if _, err := s.store.SetMatchStarred(r.Context(), id, *patch.Starred); err != nil {
			return err
		}
	}
	match, err := s.findMatch(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toMatchJSON(match))
}

// deleteMatch removes a recording and only the recording: clips have their own delete. Without clips
// the row goes too. With clips it stays as a stub with no video, the state a retention sweep leaves,
// because the clips cascade with their parent row. The response says which, since the decision is made
// here under the lock and the renderer's own clip list can lag it.
//
// It takes the maintenance lock against the archiver, which copies a recording, repoints the row and
// then deletes the source. Without the lock a delete could unlink the stale source and drop the
// repointed row, stranding the archived copy for the next launch to adopt as a phantom match. For the
// same reason the row's paths are read again under the lock.
//
// An archive pass holds that lock while it copies recordings to a slower drive, so the delete goes
// through the DeleteQueue: answered with what it did when it ran within half a minute, else 202
// {"outcome":"queued"} and done once the lock frees. Wherever it ran, the match.deleted frame
// afterwards ({id, outcome}) tells every open view, as deleteClip's does.
//
// A recording that came with an imported library is refused with a 409 and nothing changes (see
// refuseImportedMatch). It is refused here, before the queue, so that a selection of them is answered
// at once and the window can say how many were left; the delete under the lock asks again. So is one
// whose video can't be unlinked (see deleteVideo).
func (s *Server) deleteMatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	probe, err := s.findMatch(r.Context(), id)
	if err != nil {
		return err
	}
	if err := s.refuseImportedMatch(r.Context(), probe); err != nil {
		return err
	}

	outcome, queued, err := s.deletes.do(r.Context(), deleteKey{deleteKindMatch, id, probe.CreatedAt},
		func(ctx context.Context) (string, error) { return s.deleteMatchUnderLock(ctx, id, probe.CreatedAt) },
		func(outcome string) { s.hub.Publish("match.deleted", map[string]any{"id": id, "outcome": outcome}) })
	if err != nil {
		return err
	}
	if queued {
		return writeJSON(w, http.StatusAccepted, map[string]string{"outcome": "queued"})
	}
	return writeJSON(w, http.StatusOK, map[string]string{"outcome": outcome})
}

// deleteMatchUnderLock does the delete, with the maintenance lock held, and says which branch it
// took: "deleted" when the row went, "stubbed" when it stays for its clips.
//
// It deletes the recording the request found, the one with that id created at createdAt. SQLite gives
// a new row the highest id in use plus one (the schema has no AUTOINCREMENT), so if another holder of
// the lock removes the row asked for while this delete waits (boot recovery releasing an adopted row,
// or the sweeper), the next recording stored can take its id: one the state machine finalizes, which
// doesn't take the lock. A row that is gone, or is another recording now, is left as it is with its
// files and clips, and the delete is done: "deleted", since the row asked for is gone.
func (s *Server) deleteMatchUnderLock(ctx context.Context, id, createdAt int64) (string, error) {
	match, err := s.store.FindMatch(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return "deleted", nil
	}
	if err != nil {
		return "", err
	}
	if match.CreatedAt != createdAt {
		return "deleted", nil
	}
	if err := s.refuseImportedMatch(ctx, match); err != nil {
		return "", err
	}
	if err := s.deleteVideo(match.VideoPath, "match"); err != nil {
		return "", err
	}
	// Only logged when it fails: a stray thumbnail isn't worth keeping a row whose video is gone.
	_ = s.deleteFile(match.ThumbPath, "match")
	// Every other delete of a row holds the lock too, so the id still names this recording below.

	clips, err := s.store.FindClipsByMatch(ctx, id)
	if err != nil {
		return "", err
	}
	outcome := "deleted"
	if len(clips) == 0 {
		_, err = s.store.DeleteMatch(ctx, id)
	} else {
		outcome = "stubbed"
		_, err = s.store.NullVideoPath(ctx, id)
	}
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// undeletableMessage follows "The recording was not deleted: " or "3 of 5 clips were not deleted: " in
// the window's banner, so it reads for one and for many.
const undeletableMessage = "Windows couldn't remove the video file. Another program may have it open; close it there and try again."

// deleteVideo unlinks a recording's or a clip's video, and fails when the file is still there, in use
// by another program most likely. The delete then stops with the row as it was. Without its row, a
// recording left on disk would come back as a new match at the next launch, and a clip would stay
// there for good with nothing pointing at it.
func (s *Server) deleteVideo(path, owner string) error {
	if err := s.deleteFile(path, owner); err != nil {
		return &apiError{status: http.StatusConflict, message: undeletableMessage}
	}
	return nil
}

// deleteFile unlinks a file and returns, once logged, the error of one that couldn't be. A missing
// file is no error. Nor is a path outside the storage roots, from a tampered row, which is left alone:
// a delete must not be able to remove an arbitrary file.
func (s *Server) deleteFile(path, owner string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	current := s.settings.Get()
	if !settings.IsUnder(path, current.Roots()) {
		s.log.Warn("bridge: not deleting a file outside the storage roots", "file", path, "owner", owner)
		return nil
	}
	if current.IsReadOnly(path) {
		// The delete of a row with such a file is refused before it gets here. This is the last
		// guard, for a folder made read-only between that check and this line.
		s.log.Warn("bridge: not deleting a file in a read-only folder", "file", path, "owner", owner)
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.log.Warn("bridge: could not delete a file", "file", path, "owner", owner, "err", err)
		return err
	}
	return nil
}

func (s *Server) listMarkers(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	markers, err := s.store.FindMarkers(r.Context(), id)
	if err != nil {
		return err
	}
	body := make([]markerJSON, 0, len(markers))
	for _, marker := range markers {
		body = append(body, markerJSON{
			ID:           marker.ID,
			MatchID:      marker.MatchID,
			Type:         marker.Type,
			VideoOffsetS: marker.VideoOffsetS,
			GameClock:    marker.GameClock,
			Label:        nullable(marker.Label),
			Source:       marker.Source,
		})
	}
	return writeJSON(w, http.StatusOK, body)
}

func (s *Server) listPauses(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	pauses, err := s.store.FindPauses(r.Context(), id)
	if err != nil {
		return err
	}
	body := make([]pauseJSON, 0, len(pauses))
	for _, pause := range pauses {
		body = append(body, pauseJSON{ID: pause.ID, MatchID: pause.MatchID, StartWall: pause.StartWall, EndWall: pause.EndWall})
	}
	return writeJSON(w, http.StatusOK, body)
}

func (s *Server) streamMatch(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	match, err := s.findMatch(r.Context(), id)
	if err != nil {
		return err
	}
	return s.serveStored(w, r, match.VideoPath, resourceName{"Video for match", id, "pruned by retention or never recorded"})
}

// resourceName is how a stored file is described in a 404.
type resourceName struct {
	label  string
	id     int64
	absent string
}

// serveStored streams a file a row points at. The containment check keeps a tampered row, or a path
// with a ".." in it, from reading any file on the machine.
func (s *Server) serveStored(w http.ResponseWriter, r *http.Request, path string, name resourceName) error {
	if strings.TrimSpace(path) == "" {
		return notFound("%s %d is unavailable (%s)", name.label, name.id, name.absent)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return notFound("%s %d is unavailable (file missing on disk)", name.label, name.id)
	}
	if !settings.IsUnder(path, s.settings.Get().Roots()) {
		return notFound("%s %d is unavailable (outside the configured storage roots)", name.label, name.id)
	}
	return streamFile(w, r, path, maxStreamChunk, s.log)
}

// getBucketCounts reads the Clips count from the clips table: clips are no longer rows of matches, so
// the matches-derived count for that bucket is always 0.
func (s *Server) getBucketCounts(w http.ResponseWriter, r *http.Request) error {
	counts, err := s.store.BucketCounts(r.Context())
	if err != nil {
		return err
	}
	clips, err := s.store.CountClips(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, bucketCounts{
		Ranked:       counts["Ranked"],
		Unranked:     counts["Unranked"],
		Turbo:        counts["Turbo"],
		AbilityDraft: counts["AbilityDraft"],
		Event:        counts["Event"],
		Manual:       counts["Manual"],
		Clips:        clips,
		Unsorted:     counts["Unsorted"],
	})
}
