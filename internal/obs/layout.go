package obs

import "path/filepath"

// ProfileName and CollectionName are what the launch flags select by.
const (
	ProfileName    = "DotaRecorder"
	CollectionName = "DotaRecorder"
)

// Layout is the on-disk layout of the writable portable OBS. In portable mode OBS keeps everything
// under its install root: the binaries it was extracted with and a config/obs-studio tree it reads at
// launch.
type Layout struct {
	root string
}

// NewLayout returns the layout rooted at a writable directory.
func NewLayout(root string) Layout { return Layout{root: root} }

// Root is the install root.
func (l Layout) Root() string { return l.root }

// BinDir holds the executable. OBS has to be launched from here, because it resolves its data tree
// relative to the working directory and aborts on a missing theme otherwise.
func (l Layout) BinDir() string { return filepath.Join(l.root, "bin", "64bit") }

// OBS64 is the executable, present once the first-run copy has run.
func (l Layout) OBS64() string { return filepath.Join(l.BinDir(), "obs64.exe") }

// PortableMarker makes OBS read and write config under the root.
func (l Layout) PortableMarker() string { return filepath.Join(l.root, "portable_mode.txt") }

// VersionStamp records the bundled version, and drives a re-copy on a version bump.
func (l Layout) VersionStamp() string { return filepath.Join(l.root, ".dotarec-obs-version") }

func (l Layout) studioConfig() string { return filepath.Join(l.root, "config", "obs-studio") }

// WebsocketConfig is the durable place to enable the websocket server, unlike global.ini, which OBS
// wipes on each boot.
func (l Layout) WebsocketConfig() string {
	return filepath.Join(l.studioConfig(), "plugin_config", "obs-websocket", "config.json")
}

// UserIni is OBS's frontend config. Its FirstRun key keeps the auto-configuration wizard from opening.
func (l Layout) UserIni() string { return filepath.Join(l.studioConfig(), "user.ini") }

// ProfileIni is the generated recording profile.
func (l Layout) ProfileIni() string {
	return filepath.Join(l.studioConfig(), "basic", "profiles", ProfileName, "basic.ini")
}
