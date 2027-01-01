// Command notices writes bin/THIRD-PARTY-NOTICES.txt, the licenses of the open-source code inside
// dotarec.exe, which the installer puts beside it. Those licenses ask for their text to go wherever
// the code goes, binaries included.
//
// The list is read from what gets built, not kept by hand: the Go modules `go list` says are linked
// into the release build, the Go standard library, and the npm packages the frontend depends on, its
// fonts among them. A component whose license can't be found stops the run with its name, so a new
// dependency can't ship without one. Nothing is downloaded: after `task build` everything it reads is
// in the module cache and frontend/node_modules.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

const outputName = "THIRD-PARTY-NOTICES.txt"

// component is one piece of someone else's software that ships inside the app.
type component struct {
	name    string
	version string
	source  string // where its source can be had
	texts   []licenseText
}

// licenseText is one license, notice or patent grant, and the file it was read from.
type licenseText struct {
	file string
	body string
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	root, err := fetch.RepoRoot()
	if err != nil {
		return err
	}
	components, err := collect(root)
	if err != nil {
		return err
	}
	out := filepath.Join(root, "bin", outputName)
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(out, []byte(render(components)), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote %s: the licenses of %d components\n", out, len(components))
	return nil
}

// collect finds everything the release build of the repository at root carries. Its error names every
// component that has no license, not only the first.
func collect(root string) ([]component, error) {
	packages, err := linkedPackages(root)
	if err != nil {
		return nil, err
	}
	library, err := standardLibrary(root)
	if err != nil {
		return nil, err
	}
	modules, modulesErr := goComponents(packages)
	npm, npmErr := npmComponents(filepath.Join(root, "frontend"), modules)
	if err := errors.Join(modulesErr, npmErr); err != nil {
		return nil, err
	}
	return append(append([]component{library}, modules...), npm...), nil
}

func render(components []component) string {
	rule := strings.Repeat("=", 80)
	var b strings.Builder
	fmt.Fprintf(&b, `%[1]s: third-party notices

%[1]s's own code is under the MIT license, in the LICENSE file beside this one.
The open-source software listed below is built into it, under the licenses that follow
the list.

OBS Studio and ffmpeg are installed with it as separate programs, with their licenses in
obs\data\obs-studio\license and in ffmpeg\LICENSE. Their versions, where their source is
and how to ask for it are at
https://github.com/%[2]s/%[3]s#bundled-software

%[1]s is not affiliated with or endorsed by Valve. Dota 2 and the hero portraits
are the property of Valve Corporation.

`, appinfo.ProductName, appinfo.ReleaseOwner, appinfo.ReleaseRepo)
	for _, c := range components {
		fmt.Fprintf(&b, "  %s %s\n", c.name, c.version)
	}
	for _, c := range components {
		fmt.Fprintf(&b, "\n%s\n%s %s\n%s\n%s\n", rule, c.name, c.version, c.source, rule)
		for _, text := range c.texts {
			fmt.Fprintf(&b, "\n--- %s ---\n\n%s\n", text.file, text.body)
		}
	}
	return b.String()
}
