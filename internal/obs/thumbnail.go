package obs

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/settings"
)

const (
	thumbnailFormat = "jpg"
	thumbnailWidth  = 480
	thumbnailHeight = 270
)

// Thumbnails saves a JPEG of the live program scene to <videoDir>/thumbs/<id>.jpg using OBS's own
// screenshot request, so there's no extra binary.
type Thumbnails struct {
	controller *Controller
	settings   *settings.Store
	log        *slog.Logger
}

// NewThumbnails returns a Thumbnails.
func NewThumbnails(controller *Controller, store *settings.Store, logger *slog.Logger) *Thumbnails {
	return &Thumbnails{controller: controller, settings: store, log: logger}
}

// CaptureCurrentScene has to run before the stop: once the recording stops the scene goes idle and
// the capture comes back black.
func (t *Thumbnails) CaptureCurrentScene(id string) (string, error) {
	c := t.controller.client()
	if c == nil {
		return "", errors.New("cannot capture a thumbnail: OBS is not connected")
	}
	scene := currentSceneName(c, requestTimeout)
	if strings.TrimSpace(scene) == "" {
		return "", errors.New("cannot capture a thumbnail: no active OBS program scene")
	}
	out := filepath.Join(t.settings.Get().VideoDir, "thumbs", id+"."+thumbnailFormat)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", fmt.Errorf("create the thumbnail directory: %w", err)
	}
	if err := c.SaveSourceScreenshot(scene, thumbnailFormat, out, thumbnailWidth, thumbnailHeight, requestTimeout); err != nil {
		return "", fmt.Errorf("OBS SaveSourceScreenshot failed for scene %q: %w", scene, err)
	}
	t.log.Info("obs: saved the thumbnail", "id", id, "path", out)
	return out, nil
}
