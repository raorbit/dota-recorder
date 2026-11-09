// Package obs drives the app's own OBS Studio: the websocket client, the scene and audio setup, the
// portable install and its config, and the on-demand process lifecycle.
package obs

import "sync/atomic"

// Health is what is known about OBS, kept apart from GSI health so the UI can tell "GSI fine but OBS
// not connected" from "OBS recording but GSI dropped". Each flag stands alone: they're reported as they
// are and never compared with each other.
type Health struct {
	connected    atomic.Bool
	sceneActive  atomic.Bool
	recording    atomic.Bool
	captureBlack atomic.Bool
}

func (h *Health) IsConnected() bool     { return h.connected.Load() }
func (h *Health) SetConnected(v bool)   { h.connected.Store(v) }
func (h *Health) IsSceneActive() bool   { return h.sceneActive.Load() }
func (h *Health) SetSceneActive(v bool) { h.sceneActive.Store(v) }
func (h *Health) IsRecording() bool     { return h.recording.Load() }
func (h *Health) SetRecording(v bool)   { h.recording.Store(v) }

// IsCaptureBlack reports that the last check found the game capture black while recording. It's only
// cleared when the next recording arms: during a black match the user is in fullscreen Dota and only
// sees the app afterward, so a warning that died with the recording would never reach them.
func (h *Health) IsCaptureBlack() bool   { return h.captureBlack.Load() }
func (h *Health) SetCaptureBlack(v bool) { h.captureBlack.Store(v) }
