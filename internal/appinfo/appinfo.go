// Package appinfo is the app's identity: its name, the ports it claims and where it keeps its
// files. Since step 4 of the cut-over these are 0.1.x's own, so an install that updates into this app
// keeps its library, its settings and its Dota cfg where they are. It also means this app and 0.1.x
// can no longer run side by side: they would open one database and want the same ports. The identity
// the two could share a machine under ended with commit fcaf846 (docs/M5-soak-and-cutover.md).
package appinfo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const (
	// ProductName is the name Windows shows for the app: the tray tooltip, the window title, the
	// toast sender and the Add/Remove Programs entry.
	ProductName = "Dota 2 Recorder"

	// UniqueID keys the single-instance lock. It is 0.1.x's appId.
	UniqueID = "dev.dotarec.recorder"

	// GSIPort is where Dota posts game state. It is 0.1.x's port, the one the cfg that 0.1.x left
	// in Dota's folder names.
	GSIPort = 3223

	// BridgePort serves the REST and WebSocket API to the window. It is 0.1.x's port, and
	// frontend/src/api/client.ts, wails-bridge.ts and the CSP in frontend/index.html name it too.
	BridgePort = 3224

	// OBSVersion is the bundled OBS. tools/fetch-obs downloads this one, and the first-run copy stamps
	// it, so bumping it re-copies OBS on the next launch.
	OBSVersion = "32.1.2"

	// BundledOBSEnv overrides where the read-only copy of OBS is found.
	BundledOBSEnv = "DOTAREC_OBS_SOURCE"

	// FFmpegEnv overrides which ffmpeg cuts clips. 0.1.x read the same variable.
	FFmpegEnv = "DOTAREC_FFMPEG_PATH"

	// ReleaseOwner and ReleaseRepo name the GitHub repository the app updates itself from. It is the
	// name 0.1.x's updater reads too, and this repository takes it only at the hand-over (step 7 of
	// the cut-over). Until then that name is the 0.1.x repository, whose releases are all older than
	// this app, so an installed copy finds nothing newer there and reports that it is up to date.
	ReleaseOwner = "raorbit"
	ReleaseRepo  = "dota-recorder"

	// uninstallerName is the file build/windows/installer.nsi writes beside the exe.
	uninstallerName = "uninstall.exe"

	dataDirName     = "dota-recorder"
	databaseName    = "dota-recorder.sqlite"
	videoFolderName = "Dota2Rec"
)

// Version is stamped at link time (see the Taskfile). A plain go build reports "dev".
var Version = "dev"

// IsInstalledBuild reports whether this is a copy the installer put on the machine, as opposed to a
// build sitting in a source tree. Only an installed copy updates itself or registers itself to start
// at sign-in: from a build folder, either would point Windows at that folder, and an update would
// install over the real app from it. A release version alone doesn't tell them apart, because `task
// build` stamps one too, so the installer's own uninstaller beside the exe is the evidence.
func IsInstalledBuild() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	return isInstalled(Version, filepath.Dir(exe))
}

func isInstalled(version, exeDir string) bool {
	if !isInstalledVersion(version) {
		return false
	}
	info, err := os.Stat(filepath.Join(exeDir, uninstallerName))
	return err == nil && info.Mode().IsRegular()
}

func isInstalledVersion(version string) bool {
	return version != "dev" && !strings.HasSuffix(version, "-dev") && !strings.HasSuffix(version, "-debug")
}

// DataDir returns %APPDATA%\dota-recorder, the folder 0.1.x keeps its library in.
func DataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config dir: %w", err)
	}
	return filepath.Join(base, dataDirName), nil
}

// LegacyUserDataDir returns %APPDATA%\@dota-recorder\app, the folder Electron gave 0.1.x for its own
// state, named after its package, @dota-recorder/app. 0.1.x's core kept the library in DataDir, but
// its Electron shell kept two files there that this app keeps in DataDir: app-prefs.json and the
// relaunch-hidden marker. The first launch after an install has updated into this app reads both
// from here (cmd/dotarec), and nothing else in it is touched.
func LegacyUserDataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config dir: %w", err)
	}
	return filepath.Join(base, "@dota-recorder", "app"), nil
}

// LogDir returns the directory holding the app's log file.
func LogDir() (string, error) {
	return underDataDir("log")
}

// UpdatesDir returns where a downloaded installer waits to be run. The uninstaller removes it.
func UpdatesDir() (string, error) {
	return underDataDir("updates")
}

// WebviewDataDir returns the WebView2 user data folder.
func WebviewDataDir() (string, error) {
	return underDataDir("webview2")
}

// DatabasePath returns the SQLite database file. It is 0.1.x's own, the same file in the same folder,
// so an install that updates into this app opens its library in place.
func DatabasePath() (string, error) {
	return underDataDir(databaseName)
}

// OBSDir returns the writable portable OBS, %LOCALAPPDATA%\dota-recorder\obs, which is also where
// 0.1.x kept its copy. It's large and can be regenerated, so it doesn't belong in the roaming profile.
func OBSDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate the local app data dir: %w", err)
	}
	return filepath.Join(base, dataDirName, "obs"), nil
}

// DefaultVideoDir returns where recordings go until the user picks somewhere else: Dota2Rec under
// Videos, as in 0.1.x. The known-folder lookup follows a Videos folder the user has moved to another
// drive, where 0.1.x always used the one under the user's profile. That only decides anything for a
// settings.json that names no video folder, and 0.1.x writes its folder there on its first run.
func DefaultVideoDir() (string, error) {
	videos, err := windows.KnownFolderPath(windows.FOLDERID_Videos, 0)
	if err == nil {
		return filepath.Join(videos, videoFolderName), nil
	}
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		return "", fmt.Errorf("locate the videos folder: %w", err)
	}
	return filepath.Join(home, "Videos", videoFolderName), nil
}

// BundledOBSDir returns the read-only OBS to copy from, or blank if there is none: the override, then
// beside the executable as an install lays it out, then the fetched copy in a development tree.
func BundledOBSDir() string {
	if dir := os.Getenv(BundledOBSEnv); dir != "" {
		return dir
	}
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(dir, "obs"), filepath.Join(dir, "..", "build", "obs", "obs-portable"))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "build", "obs", "obs-portable"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return ""
}

// FFmpegPath returns the ffmpeg that cuts clips: the override if that file exists, then beside the
// executable as an install lays it out, then the fetched copy in a development tree. With none of
// those it is plain "ffmpeg", left for the PATH to resolve, so a clip fails with a clear error from
// the launch rather than here.
func FFmpegPath() string {
	var candidates []string
	if override := os.Getenv(FFmpegEnv); override != "" {
		candidates = append(candidates, override)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "ffmpeg", "ffmpeg.exe"),
			filepath.Join(dir, "..", "build", "ffmpeg", "ffmpeg.exe"))
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "build", "ffmpeg", "ffmpeg.exe"))
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return "ffmpeg"
}

func underDataDir(name string) (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}
