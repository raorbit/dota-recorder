// Package build holds the build resources the executable needs at run time.
package build

import _ "embed"

// Icon is the app icon in .ico format, used for the tray.
//
//go:embed icon.ico
var Icon []byte
