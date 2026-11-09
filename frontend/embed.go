// Package frontend embeds the built React app, so dotarec.exe is self-contained. `task frontend` has
// to have run first: the embed needs dist/ to exist.
package frontend

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Assets returns the built app, rooted at its index.html.
func Assets() fs.FS {
	assets, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // "dist" is a compile-time constant that the embed above guarantees exists
	}
	return assets
}
