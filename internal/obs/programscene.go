package obs

import (
	"errors"
	"os"
	"strings"
	"time"
)

// shotOutcome says how far a screenshot of the program scene got. The callers read a failure
// differently: no scene says nothing about the renderer, while a refusal of a scene OBS has is the
// lost-graphics-device signature.
type shotOutcome int

const (
	shotNoScene shotOutcome = iota
	shotRefused
	shotSaved
)

// currentSceneName returns the active program scene, or "" when OBS has none or didn't answer.
func currentSceneName(c client, timeout time.Duration) string {
	name, err := c.GetCurrentProgramScene(timeout)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(name)
}

// screenshotProgramScene saves the active scene to a temp file, hands a non-empty result to read, and
// deletes the file. It shoots the scene and never the Game Capture source, because an unhooked source
// is 0x0 and OBS refuses to shoot it, whereas a scene always renders, black when nothing is hooked.
// That is what lets a refusal mean the renderer is gone.
//
// A timeout counts as a refusal, as OBS has a scene and didn't draw it in time, unless the request
// spent its budget waiting behind another one: OBS never had a fair chance to draw it, so that and any
// other error come back to the caller as unknown.
func screenshotProgramScene(c client, tempPrefix, format string, width, height int, timeout time.Duration, read func(path string) (float64, error)) (shotOutcome, float64, error) {
	scene := currentSceneName(c, timeout)
	if scene == "" {
		return shotNoScene, 0, nil
	}

	tmp, err := os.CreateTemp("", tempPrefix+"*."+format)
	if err != nil {
		return shotNoScene, 0, err
	}
	path := tmp.Name()
	tmp.Close()
	defer os.Remove(path)

	if err := c.SaveSourceScreenshot(scene, format, path, width, height, timeout); err != nil {
		if errors.Is(err, errQueued) {
			return shotNoScene, 0, err
		}
		if errors.Is(err, errTimeout) || isRejected(err) {
			return shotRefused, 0, nil
		}
		return shotNoScene, 0, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return shotNoScene, 0, err
	}
	if info.Size() == 0 {
		return shotRefused, 0, nil
	}
	if read == nil {
		return shotSaved, 0, nil
	}
	value, err := read(path)
	if err != nil {
		return shotSaved, 0, err
	}
	return shotSaved, value, nil
}
