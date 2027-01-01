package obs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

const (
	previewFormat = "jpg"
	// The preview is 16:9 and OBS scales the scene into it.
	previewWidth  = 480
	previewHeight = 270
)

// ErrUnknownAudioKind means the kind isn't one an audio source can have.
var ErrUnknownAudioKind = errors.New("kind must be one of application|output|input")

// AudioInputOption is one thing an audio source can capture. Value is stored as the source's target
// and Label is what the picker shows.
type AudioInputOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// ScenePreview returns a small JPEG of the Dota scene as a data URI, or blank when OBS can't give one:
// it's down, still starting, or refused. obs-websocket has no video stream, so the settings page polls
// this. A black frame while Dota isn't running is still a frame, and comes back as one.
func (c *Controller) ScenePreview() string {
	if !c.EnsureConnected() {
		return ""
	}
	cl := c.connectedClient()
	if cl == nil {
		return ""
	}
	uri, err := cl.GetSourceScreenshot(SceneName, previewFormat, previewWidth, previewHeight, requestTimeout)
	if err != nil {
		c.log.Debug("obs: scene preview failed", "err", err)
		return ""
	}
	return uri
}

// AudioInputs lists what an audio source of the given kind can capture: the windows for an application
// source, the devices for the other two. With OBS down the list is empty rather than an error, so the
// settings page stays usable.
//
// obs-websocket can only list a property's values on a live input, so this creates a hidden one of the
// right kind, reads the list and removes it again.
func (c *Controller) AudioInputs(kind string) ([]AudioInputOption, error) {
	obsKind, property := kindToOBSKind(kind), audioTargetProperty(kind)
	if obsKind == "" || property == "" {
		return nil, fmt.Errorf("%w, got: %s", ErrUnknownAudioKind, kind)
	}
	none := []AudioInputOption{}
	if !c.EnsureConnected() {
		return none, nil
	}
	cl := c.connectedClient()
	if cl == nil {
		return none, nil
	}

	// A name of its own per call: the settings page can ask for several kinds at once, and a shared
	// name would have one call's cleanup remove another's probe mid-read.
	probe := probePrefix + randomSuffix()
	if err := cl.CreateHiddenInput(SceneName, probe, obsKind, requestTimeout); err != nil {
		c.log.Debug("obs: could not create an audio probe", "kind", obsKind, "err", err)
		return none, nil
	}
	defer func() {
		// A probe that survives this is swept by the next scene setup.
		if err := cl.RemoveInput(probe, requestTimeout); err != nil {
			c.log.Debug("obs: could not remove an audio probe", "probe", probe, "err", err)
		}
	}()

	items, err := cl.GetInputPropertyItems(probe, property, requestTimeout)
	if err != nil {
		c.log.Debug("obs: could not list audio targets", "kind", kind, "err", err)
		return none, nil
	}
	options := make([]AudioInputOption, 0, len(items))
	for _, item := range items {
		options = append(options, AudioInputOption{Value: item.Value, Label: item.Name})
	}
	return options, nil
}

// audioTargetProperty names the list property that holds a kind's targets, or "" for an unknown kind.
func audioTargetProperty(kind string) string {
	switch kind {
	case "application":
		return "window"
	case "output", "input":
		return "device_id"
	}
	return ""
}

func randomSuffix() string {
	var raw [16]byte
	rand.Read(raw[:]) // never fails: crypto/rand aborts the program rather than return an error
	return hex.EncodeToString(raw[:])
}
