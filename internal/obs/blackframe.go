package obs

import (
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"os"
	"sync"
	"time"
)

const (
	// blackCheckDelay lets the game-capture hook and the encoder settle.
	blackCheckDelay = 8 * time.Second

	// A loading screen or a fade can be black for a moment, so one dark sample proves
	// nothing. Only this many in a row, this far apart, do.
	blackSamples    = 3
	blackRetryDelay = 5 * time.Second

	// blackLumaThreshold is the mean luminance (0 to 255) below which the capture counts as black. It's
	// deliberately low: an unhooked capture is uniform zero, while a live Dota frame, even at night,
	// keeps a bright HUD and minimap.
	blackLumaThreshold = 3.0

	blackSampleWidth  = 320
	blackSampleHeight = 180
	blackTempPrefix   = "dotarec-blackcheck-"
)

// statusPublisher pushes a fresh status frame to the UI. The status WebSocket arrives in M2.
type statusPublisher interface {
	PublishStatus()
}

// BlackFrameGuard catches a black game capture shortly after a recording starts. A capture that fails
// to hook Dota records a full match of pure black at a normal file size, so nothing downstream would
// notice. It only detects: it never touches the recording, and any sampling failure counts as unknown.
type BlackFrameGuard struct {
	health     *Health
	publisher  statusPublisher
	log        *slog.Logger
	sampleLuma func() (float64, bool)

	mu      sync.Mutex
	pending *time.Timer
	// dark counts the samples in a row that came back black since the check was armed.
	dark int
}

// NewBlackFrameGuard returns a guard that samples through the controller. A nil publisher is allowed.
func NewBlackFrameGuard(controller *Controller, health *Health, publisher statusPublisher, logger *slog.Logger) *BlackFrameGuard {
	g := &BlackFrameGuard{health: health, publisher: publisher, log: logger}
	g.sampleLuma = func() (float64, bool) { return g.sampleProgramSceneLuma(controller.connectedClient()) }
	return g
}

// ArmCheck clears any stale warning and schedules one delayed check, replacing any still pending. It
// returns at once, because it runs on the socket reader.
func (g *BlackFrameGuard) ArmCheck() {
	g.health.SetCaptureBlack(false)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending != nil {
		g.pending.Stop()
	}
	g.dark = 0
	g.pending = time.AfterFunc(blackCheckDelay, g.runCheck)
}

// Stop cancels a pending check, for shutdown.
func (g *BlackFrameGuard) Stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending != nil {
		g.pending.Stop()
	}
}

func (g *BlackFrameGuard) runCheck() {
	// It only ever warns, so a check that fails is just one warning missed.
	defer logPanic(g.log, "the black-frame check")
	if !g.health.IsRecording() {
		return
	}
	luma, ok := g.sampleLuma()
	if !ok {
		g.log.Debug("obs: black-frame check could not sample the capture")
		return
	}
	if luma < blackLumaThreshold {
		if g.sampleAgain() {
			return
		}
		g.health.SetCaptureBlack(true)
		g.log.Warn("obs: capture appears black: the Dota window is not being captured, so this recording will be a black screen",
			"mean_luma", fmt.Sprintf("%.2f", luma), "threshold", blackLumaThreshold)
		if g.publisher != nil {
			g.publisher.PublishStatus()
		}
		return
	}
	g.health.SetCaptureBlack(false)
	g.log.Debug("obs: black-frame check ok", "mean_luma", fmt.Sprintf("%.2f", luma))
}

// sampleAgain counts a dark sample and schedules the next one, or reports false once there have been
// enough of them.
func (g *BlackFrameGuard) sampleAgain() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dark++
	if g.dark >= blackSamples {
		return false
	}
	g.pending = time.AfterFunc(blackRetryDelay, g.runCheck)
	return true
}

// sampleProgramSceneLuma measures the scene rather than the Game Capture source, because an unhooked
// source is 0x0 and OBS refuses to shoot it, which would read as unknown in exactly the failure this
// exists to catch. A scene is what's actually encoded into the recording.
func (g *BlackFrameGuard) sampleProgramSceneLuma(c client) (float64, bool) {
	if c == nil {
		return 0, false
	}
	outcome, luma, err := screenshotProgramScene(c, blackTempPrefix, "png", blackSampleWidth, blackSampleHeight, requestTimeout, decodeMeanLuma)
	if err != nil {
		g.log.Debug("obs: black-frame sample failed", "err", err)
		return 0, false
	}
	return luma, outcome == shotSaved
}

func decodeMeanLuma(path string) (float64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		return 0, err
	}
	return meanLuma(img), nil
}

// meanLuma is the mean Rec.601 luma, 0 to 255, over every pixel.
func meanLuma(img image.Image) float64 {
	bounds := img.Bounds()
	pixels := bounds.Dx() * bounds.Dy()
	if pixels == 0 {
		return 0
	}
	var sum float64
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			sum += 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
		}
	}
	return sum / float64(pixels)
}
