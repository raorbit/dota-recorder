package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeAdoptFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func readAdoptFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// The first launch on the data folder an install brought from 0.1.x. Nothing is imported: the app
// opens the settings and the records 0.1.x left, in place.
//
//   - orphan-adoption-floors.json and orphan-adoption-release.json are 0.1.x's, written by its Jackson
//     with spaces round the colons and CRLF. They have to be exactly as they were afterwards: a floor
//     cleared or moved would let the scan adopt the user's own OBS files, and a release run a second
//     time would take rows out of the library.
//   - The floor 0.1.x set still decides what the scan adopts: a recording 0.1.x was killed in, written
//     after the floor, comes into the library, and the user's own older file stays out.
//   - readOnlyDirs, which only a soak import ever wrote, is gone from settings.json itself.
//   - 0.1.x's OBS password and port, its GSI token and its disk cap are kept as they were.
func TestTheFirstLaunchOnALegacyDataFolderAdoptsItInPlace(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	video := filepath.Join(dir, "video")
	floor := time.Now().Add(-time.Hour).UnixMilli()

	// How both apps name a folder in the floors file: absolute, backslashes, no trailing one, lower case.
	key, err := json.Marshal(strings.ToLower(strings.TrimRight(video, `\`)))
	if err != nil {
		t.Fatal(err)
	}
	floors := "{\r\n  \"version\" : 1,\r\n  \"floors\" : {\r\n    " + string(key) + " : " + strconv.FormatInt(floor, 10) + "\r\n  }\r\n}"
	release := "{\"version\":1,\"releasedAtMs\":" + strconv.FormatInt(floor+1000, 10) + ",\"rows\":3}"
	videoJSON, err := json.Marshal(video)
	if err != nil {
		t.Fatal(err)
	}
	floorsPath := writeAdoptFile(t, filepath.Join(data, "orphan-adoption-floors.json"), floors)
	releasePath := writeAdoptFile(t, filepath.Join(data, "orphan-adoption-release.json"), release)
	settingsPath := writeAdoptFile(t, filepath.Join(data, "settings.json"), `{
  "resolution" : "1920x1080",
  "retentionCapGb" : 400,
  "obsHost" : "127.0.0.1",
  "obsPort" : 4466,
  "obsPassword" : "password-from-0.1.x",
  "videoDir" : `+string(videoJSON)+`,
  "previousVideoDirs" : [ ],
  "gsiAuthToken" : "token-from-0.1.x",
  "readOnlyDirs" : [ `+string(videoJSON)+` ]
}`)

	killedIn := writeAdoptFile(t, filepath.Join(video, "2026-11-29 20-15-00.mp4"), "a recording 0.1.x was killed in")
	after := time.UnixMilli(floor + 60_000)
	if err := os.Chtimes(killedIn, after, after); err != nil {
		t.Fatal(err)
	}
	personal := writeAdoptFile(t, filepath.Join(video, "2026-11-01 09-00-00.mp4"), "the user's own OBS recording")
	before := time.UnixMilli(floor - 60_000)
	if err := os.Chtimes(personal, before, before); err != nil {
		t.Fatal(err)
	}

	c := startDryRun(t, dir)

	type row struct {
		VideoPath string `json:"videoPath"`
	}
	var matches []row
	deadline := time.Now().Add(15 * time.Second)
	for {
		matches = bridgeGet[[]row](t, c, "/matches")
		if len(matches) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(matches) != 1 || !strings.EqualFold(matches[0].VideoPath, killedIn) {
		t.Fatalf("the library holds %+v, want only the recording written after 0.1.x's floor, %s", matches, killedIn)
	}

	if got := readAdoptFile(t, floorsPath); got != floors {
		t.Errorf("orphan-adoption-floors.json changed to:\n%s", got)
	}
	if got := readAdoptFile(t, releasePath); got != release {
		t.Errorf("orphan-adoption-release.json changed to:\n%s", got)
	}
	if _, err := os.Stat(personal); err != nil {
		t.Errorf("the user's own recording: %v", err)
	}

	saved := readAdoptFile(t, settingsPath)
	if strings.Contains(saved, "readOnlyDirs") {
		t.Errorf("settings.json still carries readOnlyDirs:\n%s", saved)
	}
	var kept struct {
		RetentionCapGB int    `json:"retentionCapGb"`
		OBSPort        int    `json:"obsPort"`
		OBSPassword    string `json:"obsPassword"`
		VideoDir       string `json:"videoDir"`
		GSIAuthToken   string `json:"gsiAuthToken"`
	}
	if err := json.Unmarshal([]byte(saved), &kept); err != nil {
		t.Fatalf("settings.json: %v\n%s", err, saved)
	}
	if kept.RetentionCapGB != 400 || kept.OBSPort != 4466 || kept.OBSPassword != "password-from-0.1.x" ||
		kept.VideoDir != video || kept.GSIAuthToken != "token-from-0.1.x" {
		t.Errorf("settings.json no longer holds what 0.1.x saved: %+v", kept)
	}

	// The folder as this start found it is kept beside it, the key the start cleared included.
	asFound := filepath.Join(data, keptLibraryDir)
	if got := readAdoptFile(t, filepath.Join(asFound, "settings.json")); !strings.Contains(got, "readOnlyDirs") || !strings.Contains(got, "token-from-0.1.x") {
		t.Errorf("the kept settings.json is not the one 0.1.x left:\n%s", got)
	}
	if got := readAdoptFile(t, filepath.Join(asFound, "orphan-adoption-floors.json")); got != floors {
		t.Errorf("the kept floors file holds:\n%s", got)
	}
	if got := readAdoptFile(t, filepath.Join(asFound, "orphan-adoption-release.json")); got != release {
		t.Errorf("the kept release file holds:\n%s", got)
	}
}

// A data folder that never had the key is the usual case, and its settings.json isn't rewritten for
// nothing: the adoption saves only when there is something to clear.
func TestALaunchWithNoReadOnlyFoldersLeavesTheSettingsFileAlone(t *testing.T) {
	dir := t.TempDir()
	video := filepath.Join(dir, "video")
	videoJSON, err := json.Marshal(video)
	if err != nil {
		t.Fatal(err)
	}
	content := `{ "retentionCapGb" : 400, "videoDir" : ` + string(videoJSON) + ` }`
	settingsPath := writeAdoptFile(t, filepath.Join(dir, "data", "settings.json"), content)

	startDryRun(t, dir)

	if got := readAdoptFile(t, settingsPath); got != content {
		t.Errorf("settings.json was rewritten:\n%s", got)
	}
}
