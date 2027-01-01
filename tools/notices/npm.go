package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

// licensedByModule names the Go module whose license covers an npm package published without one.
// Wails' runtime is built from a folder of the Wails repository, and its package leaves out the
// license that sits at the repository's root.
var licensedByModule = map[string]string{
	"@wailsio/runtime": "github.com/wailsapp/wails/v3",
}

type packageJSON struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	PeerDependenciesMeta map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
}

// npmComponents is the packages frontend/package.json depends on, and all they depend on in turn. The
// dev dependencies build and test the frontend and don't go into it. modules lends its licenses to
// the packages licensedByModule names.
func npmComponents(frontend string, modules []component) ([]component, error) {
	dirs, err := productionPackages(frontend)
	if err != nil {
		return nil, err
	}
	var components []component
	var problems []error
	for _, dir := range dirs {
		c, err := npmComponent(dir, modules)
		if err != nil {
			problems = append(problems, fmt.Errorf("npm package %s: %w", c.name, err))
			continue
		}
		components = append(components, c)
	}
	slices.SortFunc(components, func(a, b component) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.version, b.version))
	})
	return components, errors.Join(problems...)
}

func npmComponent(dir string, modules []component) (component, error) {
	manifest, err := readPackageJSON(dir)
	if err != nil {
		return component{name: dir}, err
	}
	c := component{
		name:    manifest.Name,
		version: manifest.Version,
		source:  "https://www.npmjs.com/package/" + manifest.Name + "/v/" + manifest.Version,
	}
	c.texts, err = licenseFiles(dir, dir)
	if module := licensedByModule[c.name]; module != "" && errors.Is(err, errNoLicense) {
		c.texts, err = moduleLicense(module, modules)
	}
	if err != nil {
		return c, err
	}
	var sources []string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir() && entry.Name() == "node_modules":
			return fs.SkipDir // other packages, each listed on its own
		case !entry.IsDir() && slices.Contains([]string{".js", ".mjs", ".cjs"}, filepath.Ext(path)):
			sources = append(sources, path)
		}
		return nil
	})
	if err != nil {
		return c, err
	}
	c.texts, err = addLicenseComments(c.texts, dir, sources)
	return c, err
}

// moduleLicense is the license at the root of a linked module.
func moduleLicense(path string, modules []component) ([]licenseText, error) {
	for _, module := range modules {
		if module.name == path {
			return module.texts[:1:1], nil
		}
	}
	return nil, fmt.Errorf("%w, and the Go module %s that has it isn't linked", errNoLicense, path)
}

// productionPackages is the folders of the packages npm installed for the frontend's own code. A peer
// dependency counts unless it is an optional one, and an optional dependency counts if it is there.
func productionPackages(frontend string) ([]string, error) {
	seen := map[string]bool{}
	var visit func(dir string) error
	visit = func(dir string) error {
		manifest, err := readPackageJSON(dir)
		if err != nil {
			return err
		}
		needed := maps.Clone(manifest.Dependencies)
		if needed == nil {
			needed = map[string]string{}
		}
		for name, version := range manifest.PeerDependencies {
			if !manifest.PeerDependenciesMeta[name].Optional {
				needed[name] = version
			}
		}
		// npm lets an optional dependency be listed as an ordinary one too, and optional wins.
		maps.Copy(needed, manifest.OptionalDependencies)
		for _, name := range slices.Sorted(maps.Keys(needed)) {
			found := findPackage(frontend, dir, name)
			if found == "" {
				if _, optional := manifest.OptionalDependencies[name]; optional {
					continue
				}
				return fmt.Errorf("npm package %s, which %s needs, isn't installed; run npm ci in frontend", name, manifest.Name)
			}
			if !seen[found] {
				seen[found] = true
				if err := visit(found); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(frontend); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// findPackage looks where Node looks for a package imported from dir: in dir's own node_modules, then
// in each folder above it, up to the frontend's.
func findPackage(frontend, dir, name string) string {
	for {
		found := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
		if fetch.Exists(filepath.Join(found, "package.json")) {
			return found
		}
		if dir == frontend {
			return ""
		}
		dir = filepath.Dir(dir)
	}
}

func readPackageJSON(dir string) (packageJSON, error) {
	var manifest packageJSON
	path := filepath.Join(dir, "package.json")
	body, err := os.ReadFile(path)
	if err != nil {
		return manifest, err
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return manifest, fmt.Errorf("%s: %w", path, err)
	}
	return manifest, nil
}
