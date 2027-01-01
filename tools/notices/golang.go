package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// goPackage is the part of `go list -json` this tool reads.
type goPackage struct {
	Dir      string
	Standard bool
	GoFiles  []string
	Module   *goModule
}

type goModule struct {
	Path    string
	Version string
	Dir     string
	Main    bool
}

// linkedPackages lists the packages in dotarec.exe, for the platform, tags and cgo setting
// `task build` builds it with.
func linkedPackages(root string) ([]goPackage, error) {
	out, err := runGo(root, "list", "-deps", "-tags", "production", "-json=Dir,Standard,GoFiles,Module", "./cmd/dotarec")
	if err != nil {
		return nil, err
	}
	var packages []goPackage
	for decoder := json.NewDecoder(bytes.NewReader(out)); ; {
		var p goPackage
		if err := decoder.Decode(&p); errors.Is(err, io.EOF) {
			return packages, nil
		} else if err != nil {
			return nil, fmt.Errorf("read go list's output: %w", err)
		}
		packages = append(packages, p)
	}
}

func runGo(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0", "GOPROXY=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", args[0], err, stderr.String())
	}
	return out, nil
}

// standardLibrary is Go's own, which every Go program is partly made of.
func standardLibrary(root string) (component, error) {
	out, err := runGo(root, "env", "-json", "GOROOT", "GOVERSION")
	if err != nil {
		return component{}, err
	}
	var env struct{ GOROOT, GOVERSION string }
	if err := json.Unmarshal(out, &env); err != nil {
		return component{}, fmt.Errorf("read go env's output: %w", err)
	}
	c := component{
		name:    "Go standard library",
		version: env.GOVERSION,
		source:  "https://github.com/golang/go/tree/" + env.GOVERSION,
	}
	c.texts, err = licenseFiles(env.GOROOT, env.GOROOT)
	if err != nil {
		return component{}, fmt.Errorf("%s: %w", c.name, err)
	}
	return c, nil
}

// goComponents is the modules the packages come from, this repository's own left out.
func goComponents(packages []goPackage) ([]component, error) {
	linked := map[string][]goPackage{}
	for _, p := range packages {
		switch {
		case p.Standard:
		case p.Module == nil:
			return nil, fmt.Errorf("%s is in no Go module, so its license can't be looked up", p.Dir)
		case !p.Module.Main:
			linked[p.Module.Path] = append(linked[p.Module.Path], p)
		}
	}
	var components []component
	var problems []error
	for _, path := range slices.Sorted(maps.Keys(linked)) {
		c, err := moduleComponent(linked[path])
		if err != nil {
			problems = append(problems, fmt.Errorf("the Go module %s: %w", path, err))
			continue
		}
		components = append(components, c)
	}
	return components, errors.Join(problems...)
}

// moduleComponent reads the licenses of one module from the packages of it that are linked. Code a
// module took from elsewhere can have a license of its own, in a folder between the module's root and
// the package (Wails' WebView2 loader has one) or only in a source file's comment (Wails' ring queue).
func moduleComponent(packages []goPackage) (component, error) {
	module := packages[0].Module
	c := component{
		name:    module.Path,
		version: module.Version,
		source:  "https://pkg.go.dev/" + module.Path + "@" + module.Version,
	}
	if module.Dir == "" {
		return component{}, errors.New("it isn't in the module cache; build the app first")
	}
	dirs := map[string]bool{}
	var sources []string
	for _, p := range packages {
		for dir := p.Dir; dir != module.Dir; dir = filepath.Dir(dir) {
			if !strings.HasPrefix(dir, module.Dir) {
				return component{}, fmt.Errorf("its package in %s is outside its folder %s", p.Dir, module.Dir)
			}
			dirs[dir] = true
		}
		for _, name := range p.GoFiles {
			sources = append(sources, filepath.Join(p.Dir, name))
		}
	}
	var err error
	if c.texts, err = licenseFiles(module.Dir, module.Dir); err != nil {
		return component{}, err
	}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		texts, err := licenseFiles(module.Dir, dir)
		if err != nil && !errors.Is(err, errNoLicense) {
			return component{}, err
		}
		c.texts = append(c.texts, texts...)
	}
	slices.Sort(sources)
	c.texts, err = addLicenseComments(c.texts, module.Dir, sources)
	return c, err
}
