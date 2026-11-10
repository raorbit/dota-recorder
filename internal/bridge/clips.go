package bridge

import (
	"context"
	"errors"
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/store"
)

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

// createClip is where the ffmpeg clipper plugs in, and until then says so plainly instead of failing
// with a bare 404 the renderer can't explain.
func (s *Server) createClip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := s.findMatch(r.Context(), id); err != nil {
		return err
	}
	return &apiError{status: http.StatusNotImplemented, message: "Cutting clips isn't available in this build yet."}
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
// the archiver moves clips like any other file. The frame afterwards tells every open view, since a
// delete can start in the player's strip or the Clips bucket and neither polls.
func (s *Server) deleteClip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	probe, err := s.findClip(r.Context(), id)
	if err != nil {
		return err
	}

	ctx := context.WithoutCancel(r.Context())
	if err := s.deleteClipLocked(ctx, id); err != nil {
		return err
	}
	s.hub.Publish("clip.deleted", map[string]any{"clipId": id, "parentMatchId": probe.ParentMatchID})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) deleteClipLocked(ctx context.Context, id int64) error {
	s.maintenance.Lock()
	defer s.maintenance.Unlock()

	clip, err := s.store.FindClip(ctx, id)
	if err == nil {
		s.deleteFileQuietly(clip.VideoPath, "clip")
		s.deleteFileQuietly(clip.ThumbPath, "clip")
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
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
