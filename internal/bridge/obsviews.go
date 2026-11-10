package bridge

import (
	"errors"
	"net/http"

	"github.com/raorbit/dota-recorder-go/internal/obs"
)

// scenePreview is GET /obs/preview. DataURI is a ready-to-use data:image/jpeg URI, or null when OBS
// has no frame to give.
type scenePreview struct {
	DataURI *string `json:"dataUri"`
}

func (s *Server) registerOBSRoutes() {
	s.route("GET /obs/preview", s.getScenePreview)
	s.route("GET /audio/inputs", s.getAudioInputs)
}

// getScenePreview is polled by the recording settings page. It always answers 200: with OBS down,
// still starting or absent, the frame is null and the page shows its placeholder. The picture comes
// back inside the JSON because an <img> can't send the token header.
func (s *Server) getScenePreview(w http.ResponseWriter, _ *http.Request) error {
	if s.obs == nil {
		return writeJSON(w, http.StatusOK, scenePreview{})
	}
	return writeJSON(w, http.StatusOK, scenePreview{DataURI: nullable(s.obs.ScenePreview())})
}

// getAudioInputs lists what an audio source of the given kind can capture. An empty list is a normal
// answer while OBS is down, so the settings page stays usable and asks again once OBS is up.
func (s *Server) getAudioInputs(w http.ResponseWriter, r *http.Request) error {
	kind := r.URL.Query().Get("kind")
	if !obs.IsAudioKind(kind) {
		return badRequest("kind must be one of application|output|input, got: %s", kind)
	}
	if s.obs == nil {
		return writeJSON(w, http.StatusOK, []obs.AudioInputOption{})
	}
	options, err := s.obs.AudioInputs(kind)
	if errors.Is(err, obs.ErrUnknownAudioKind) {
		return badRequest("%s", err.Error())
	}
	if err != nil {
		return err
	}
	if options == nil {
		options = []obs.AudioInputOption{}
	}
	return writeJSON(w, http.StatusOK, options)
}
