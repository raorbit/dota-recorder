package bridge

import (
	"context"
	"errors"
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/clip"
	"github.com/raorbit/dota-recorder-go/internal/store"
)

// ClipCutter queues a clip of a match's recording and returns the new clip's id. A refusal the user
// should read comes back as a *clip.ValidationError.
type ClipCutter interface {
	CreateManual(ctx context.Context, matchRowID int64, startS, endS float64, label string) (int64, error)
}

// clipJSON is the row as the renderer reads it (Clip in frontend/src/api/client.ts).
type clipJSON struct {
	ID            int64   `json:"id"`
	ParentMatchID int64   `json:"parentMatchId"`
	Kind          string  `json:"kind"`
	TriggerReason *string `json:"triggerReason"`
	StartOffsetS  float64 `json:"startOffsetS"`
	EndOffsetS    float64 `json:"endOffsetS"`
	Label         *string `json:"label"`
	VideoPath     *string `json:"videoPath"`
	ThumbPath     *string `json:"thumbPath"`
	FileSizeBytes *int64  `json:"fileSizeBytes"`
	Status        string  `json:"status"`
	Error         *string `json:"error"`
	CreatedAt     int64   `json:"createdAt"`
	Starred       bool    `json:"starred"`
}

func toClipJSON(c store.Clip) clipJSON {
	return clipJSON{
		ID:            c.ID,
		ParentMatchID: c.ParentMatchID,
		Kind:          c.Kind,
		TriggerReason: nullable(c.TriggerReason),
		StartOffsetS:  c.StartOffsetS,
		EndOffsetS:    c.EndOffsetS,
		Label:         nullable(c.Label),
		VideoPath:     nullable(c.VideoPath),
		ThumbPath:     nullable(c.ThumbPath),
		FileSizeBytes: c.FileSizeBytes,
		Status:        c.Status,
		Error:         nullable(c.Error),
		CreatedAt:     c.CreatedAt,
		Starred:       c.Starred,
	}
}

func toClipsJSON(clips []store.Clip) []clipJSON {
	body := make([]clipJSON, 0, len(clips))
	for _, clip := range clips {
		body = append(body, toClipJSON(clip))
	}
	return body
}

func (s *Server) registerClipRoutes() {
	s.route("GET /clips", s.listAllClips)
	s.route("GET /matches/{id}/clips", s.listMatchClips)
	s.route("POST /matches/{id}/clips", s.createClip)
	s.route("PATCH /clips/{id}", s.patchClip)
	s.route("DELETE /clips/{id}", s.deleteClip)
	s.route("GET /clips/{id}/video/stream", s.streamClip)
	s.route("GET /clips/{id}/thumb", s.streamClipThumb)
}

func (s *Server) listAllClips(w http.ResponseWriter, r *http.Request) error {
	clips, err := s.store.FindAllClips(r.Context())
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toClipsJSON(clips))
}

func (s *Server) listMatchClips(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	clips, err := s.store.FindClipsByMatch(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toClipsJSON(clips))
}

// createClip queues a clip and answers 202 with its row, still pending: the cut happens in the
// background and its progress arrives as clip.progress and clip.ready frames.
func (s *Server) createClip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	var request struct {
		StartOffsetS float64 `json:"startOffsetS"`
		EndOffsetS   float64 `json:"endOffsetS"`
		Label        string  `json:"label"`
	}
	if err := decodeBody(w, r, &request); err != nil {
		return err
	}
	clipID, err := s.clips.CreateManual(r.Context(), id, request.StartOffsetS, request.EndOffsetS, request.Label)
	var refused *clip.ValidationError
	if errors.As(err, &refused) {
		return badRequest("%s", refused.Message)
	}
	if err != nil {
		return err
	}
	created, err := s.findClip(r.Context(), clipID)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusAccepted, toClipJSON(created))
}

func (s *Server) findClip(ctx context.Context, id int64) (store.Clip, error) {
	clip, err := s.store.FindClip(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.Clip{}, notFound("No clip %d", id)
	}
	return clip, err
}

func (s *Server) patchClip(w http.ResponseWriter, r *http.Request) error {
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
	if patch.Starred != nil {
		updated, err := s.store.SetClipStarred(r.Context(), id, *patch.Starred)
		if err != nil {
			return err
		}
		if updated == 0 {
			return notFound("No clip %d", id)
		}
	}
	clip, err := s.findClip(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, toClipJSON(clip))
}

// deleteClip removes a clip's files and then its row, under the same lock and re-read as deleteMatch:
// the archiver moves clips like any other file. Like deleteMatch it goes through the DeleteQueue, so
// it answers 204 once done, or 202 {"outcome":"queued"} while it waits for the lock. The frame
// afterwards tells every open view, since a delete can start in the player's strip or the Clips bucket
// and neither polls. A clip that came with an imported library is refused as such a recording is.
func (s *Server) deleteClip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	probe, err := s.findClip(r.Context(), id)
	if err != nil {
		return err
	}
	if err := s.refuseImportedClip(r.Context(), probe); err != nil {
		return err
	}

	_, queued, err := s.deletes.do(r.Context(), deleteKey{deleteKindClip, id, probe.CreatedAt},
		func(ctx context.Context) (string, error) {
			return "deleted", s.deleteClipUnderLock(ctx, id, probe.CreatedAt, probe.ParentMatchID)
		},
		func(string) {
			s.hub.Publish("clip.deleted", map[string]any{"clipId": id, "parentMatchId": probe.ParentMatchID})
		})
	if err != nil {
		return err
	}
	if queued {
		return writeJSON(w, http.StatusAccepted, map[string]string{"outcome": "queued"})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// deleteClipUnderLock does the delete with the maintenance lock held, of the clip the request found:
// the one with that id, created at createdAt and cut from parentMatchID.
//
// SQLite gives a new row the highest id in use plus one (the schema has no AUTOINCREMENT), and a
// clip's row is added without the lock (a manual cut, a finalized match's auto clips). So if a storage
// pass drops the clip asked for while this delete waits (the sweeper drops one whose file went
// missing), the next clip cut can take its id. Finding another clip there, the delete leaves it and
// its files alone and is done, as for a clip already gone.
func (s *Server) deleteClipUnderLock(ctx context.Context, id, createdAt, parentMatchID int64) error {
	clip, err := s.store.FindClip(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if clip.CreatedAt != createdAt || clip.ParentMatchID != parentMatchID {
		return nil
	}
	if err := s.refuseImportedClip(ctx, clip); err != nil {
		return err
	}
	if err := s.deleteVideo(clip.VideoPath, "clip"); err != nil {
		return err
	}
	_ = s.deleteFile(clip.ThumbPath, "clip")
	// Every other delete of a row holds the lock too, so the id still names this clip here.
	return s.store.DeleteClip(ctx, id)
}

func (s *Server) streamClip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	clip, err := s.findClip(r.Context(), id)
	if err != nil {
		return err
	}
	return s.serveStored(w, r, clip.VideoPath, resourceName{"Video for clip", id, "not yet rendered or generation failed"})
}

func (s *Server) streamClipThumb(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	clip, err := s.findClip(r.Context(), id)
	if err != nil {
		return err
	}
	return s.serveStored(w, r, clip.ThumbPath, resourceName{"Thumbnail for clip", id, "not yet rendered or generation failed"})
}
