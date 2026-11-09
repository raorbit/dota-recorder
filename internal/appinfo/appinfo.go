// Package appinfo is the app's identity: its name, the ports it claims and where it keeps its
// files. Until cut-over these all differ from 0.1.x, so the two apps can run side by side without
// touching each other's data, ports or install.
package appinfo

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	// ProductName is the name Windows shows for the app: the tray tooltip, the window title, the
	// toast sender and the Add/Remove Programs entry.
	ProductName = "Dota 2 Recorder (Go)"

	// UniqueID keys the single-instance lock.
	UniqueID = "dev.dotarec.recorder.go"

	// GSIPort is where Dota posts game state. 0.1.x uses 3223.
	GSIPort = 3323

	// BridgePort serves the REST and WebSocket API to the window. 0.1.x uses 3224, and
	// frontend/src/api/client.ts plus the CSP in frontend/index.html name this port too.
	BridgePort = 3324

	dataDirName = "dota-recorder-go"
)

// Version is stamped at link time (see the Taskfile). A plain go build reports "dev".
var Version = "dev"

// DataDir returns %APPDATA%\dota-recorder-go.
func DataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate the user config dir: %w", err)
	}
	return filepath.Join(base, dataDirName), nil
}

// LogDir returns the directory holding the app's log file.
func LogDir() (string, error) {
	return underDataDir("log")
}

// WebviewDataDir returns the WebView2 user data folder.
func WebviewDataDir() (string, error) {
	return underDataDir("webview2")
}

func underDataDir(name string) (string, error) {
	dir, err := DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}
