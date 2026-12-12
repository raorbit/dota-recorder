package obs

import (
	"errors"
	"fmt"
	"time"
)

// errTimeout means OBS didn't answer within the caller's budget. It's a real answer for this layer:
// the render probe reads it as a refusal and the scene setup must not read it as a verdict.
var errTimeout = errors.New("OBS did not respond in time")

// errQueued is a timeout of a request that had to wait behind another one, since the connection sends
// one at a time. OBS either never got it or got it with part of its budget already spent, so unlike a
// plain timeout it says nothing about OBS, and the render probe reads it as unknown.
var errQueued = fmt.Errorf("%w: the request waited behind another one", errTimeout)

// errConnectionLost means the websocket went away while a request was waiting.
var errConnectionLost = errors.New("the connection to OBS was lost")

// rejectedError means OBS answered and said no.
type rejectedError struct{ message string }

func (e *rejectedError) Error() string { return e.message }

func isRejected(err error) bool {
	var rejected *rejectedError
	return errors.As(err, &rejected)
}

// versionInfo is what GetVersion reports.
type versionInfo struct {
	RPCVersion       int
	OBSVersion       string
	WebSocketVersion string
}

// inputInfo is one entry of GetInputList.
type inputInfo struct {
	Name string
	Kind string
}

// propertyItem is one entry of a list property, such as one audio device.
type propertyItem struct {
	Name  string
	Value string
}

// recordStatus is one GetRecordStatus answer.
type recordStatus struct {
	Active     bool
	Paused     bool
	DurationMs int64
	Bytes      int64
}

// canvasFit is the bounds transform that fits a source to the canvas.
type canvasFit struct {
	BoundsWidth  float64
	BoundsHeight float64
}

// client is what this package needs from obs-websocket. Every call carries its own time budget,
// because the calls made under the state machine's lock have to fail in a second while the rest may
// take five.
type client interface {
	GetVersion(timeout time.Duration) (versionInfo, error)
	GetCurrentProgramScene(timeout time.Duration) (string, error)
	GetSceneList(timeout time.Duration) ([]string, error)
	CreateScene(name string, timeout time.Duration) error
	SetCurrentProgramScene(name string, timeout time.Duration) error
	GetInputList(timeout time.Duration) ([]inputInfo, error)
	CreateInput(scene, name, kind string, settings map[string]any, timeout time.Duration) error
	// CreateHiddenInput creates an input whose scene item is disabled, so it never reaches the picture.
	CreateHiddenInput(scene, name, kind string, timeout time.Duration) error
	RemoveInput(name string, timeout time.Duration) error
	GetInputPropertyItems(input, property string, timeout time.Duration) ([]propertyItem, error)
	SetInputSettings(name string, settings map[string]any, timeout time.Duration) error
	SetInputVolume(name string, multiplier float64, timeout time.Duration) error
	SetInputMute(name string, muted bool, timeout time.Duration) error
	GetInputMute(name string, timeout time.Duration) (bool, error)
	GetSceneItemID(scene, source string, timeout time.Duration) (int, error)
	FitSceneItemToCanvas(scene string, itemID int, fit canvasFit, timeout time.Duration) error
	StartRecord(timeout time.Duration) error
	StopRecord(timeout time.Duration) (string, error)
	GetRecordStatus(timeout time.Duration) (recordStatus, error)
	SaveSourceScreenshot(source, format, path string, width, height int, timeout time.Duration) error
	// GetSourceScreenshot returns the picture as a data URI.
	GetSourceScreenshot(source, format string, width, height int, timeout time.Duration) (string, error)
	Close()
}

// connectConfig says how to reach OBS and who to tell about what it does.
type connectConfig struct {
	Address       string
	Password      string
	OnRecordState func(outputState, outputPath string)
	OnLost        func()
}

// dialFunc opens an identified connection, or fails. It never blocks long.
type dialFunc func(connectConfig) (client, error)
