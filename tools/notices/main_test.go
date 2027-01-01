package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

const mitWords = "Permission is hereby granted, free of charge, to any person"

// writeTree writes files under a new folder, by their slash-separated paths in it.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func fileNames(c component) []string {
	var names []string
	for _, text := range c.texts {
		names = append(names, text.file)
	}
	return names
}

func TestLicenseFilesNeedsALicenseThatSaysSomething(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  []string // blank when it has to fail
	}{
		"a license":                  {map[string]string{"LICENSE": "MIT"}, []string{"LICENSE"}},
		"the British spelling":       {map[string]string{"licence.md": "MIT"}, []string{"licence.md"}},
		"COPYING":                    {map[string]string{"COPYING": "MIT"}, []string{"COPYING"}},
		"a license and its notices":  {map[string]string{"NOTICE": "a", "LICENSE-3RD-PARTY.md": "b", "LICENSE": "c", "PATENTS": "d"}, []string{"LICENSE", "LICENSE-3RD-PARTY.md", "NOTICE", "PATENTS"}},
		"nothing":                    {map[string]string{"README.md": "MIT"}, nil},
		"a notice with no license":   {map[string]string{"NOTICE": "a"}, nil},
		"an empty license":           {map[string]string{"LICENSE": " \n"}, nil},
		"code that is about license": {map[string]string{"license.go": "package x", "license.js": "x"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeTree(t, c.files)
			texts, err := licenseFiles(dir, dir)
			if c.want == nil {
				if err == nil || !strings.Contains(err.Error(), dir) {
					t.Fatalf("read %v with the error %v, want one that names %s", texts, err, dir)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := fileNames(component{texts: texts}); !slices.Equal(got, c.want) {
				t.Errorf("read %q, want %q", got, c.want)
			}
		})
	}
}

func TestGoComponentsFindsTheLicensesInsideAModuleToo(t *testing.T) {
	root := writeTree(t, map[string]string{
		"b/LICENSE":              "b's license\r\n",
		"b/loader/LICENSE":       "the loader's license",
		"b/loader/deep/x.go":     "// Code from elsewhere\n/*\nCopyright (c) someone\n\n" + mitWords + "\n*/\npackage deep\n",
		"b/loader/deep/y.go":     "package deep\n\n// Copyright (c) someone\n//\n// " + mitWords + "\n",
		"b/unlinked/LICENSE":     "not linked",
		"b/z.go":                 "// Use of this source code is governed by the license in LICENSE.\npackage b\n",
		"a/LICENSE":              "Copyright (c) a\n\n" + mitWords,
		"a/a.go":                 "/*\n * Copyright (c) a\n *\n * " + mitWords + "\n */\npackage a\n",
		"ours/cmd/main.go":       "package main\n",
		"go/src/strings/find.go": "package strings\n",
	})
	in := func(path string) string { return filepath.Join(root, filepath.FromSlash(path)) }
	a := &goModule{Path: "example.com/a", Version: "v1.0.0", Dir: in("a")}
	b := &goModule{Path: "example.com/b", Version: "v2.0.0", Dir: in("b")}

	got, err := goComponents([]goPackage{
		{Dir: in("b/loader/deep"), GoFiles: []string{"y.go", "x.go"}, Module: b},
		{Dir: in("go/src/strings"), GoFiles: []string{"find.go"}, Standard: true},
		{Dir: in("b"), GoFiles: []string{"z.go"}, Module: b},
		{Dir: in("a"), GoFiles: []string{"a.go"}, Module: a},
		{Dir: in("ours/cmd"), GoFiles: []string{"main.go"}, Module: &goModule{Path: "example.com/ours", Dir: in("ours"), Main: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].name != "example.com/a" || got[1].name != "example.com/b" {
		t.Fatalf("found %+v, want example.com/a and example.com/b", got)
	}
	// The comment in a.go is a's own license again.
	if files := fileNames(got[0]); !slices.Equal(files, []string{"LICENSE"}) {
		t.Errorf("a's licenses come from %q, want only LICENSE", files)
	}
	// x.go and y.go hold the same license, but only x.go says where the code is from.
	if files := fileNames(got[1]); !slices.Equal(files, []string{"LICENSE", "loader/LICENSE", "loader/deep/x.go"}) {
		t.Errorf("b's licenses come from %q", files)
	}
	if want := "Code from elsewhere\n\nCopyright (c) someone\n\n" + mitWords; got[1].texts[2].body != want {
		t.Errorf("the license in x.go reads %q, want %q", got[1].texts[2].body, want)
	}
	if got[1].texts[0].body != "b's license" {
		t.Errorf("b's license reads %q", got[1].texts[0].body)
	}
}

func TestEveryGoModuleWithoutALicenseIsNamed(t *testing.T) {
	root := writeTree(t, map[string]string{
		"a/a.go":         "package a\n",
		"b/b.go":         "package b\n",
		"b/only/LICENSE": "covers this folder, not the module",
		"b/only/x.go":    "package only\n",
	})
	_, err := goComponents([]goPackage{
		{Dir: filepath.Join(root, "a"), Module: &goModule{Path: "example.com/a", Dir: filepath.Join(root, "a")}},
		{Dir: filepath.Join(root, "b", "only"), Module: &goModule{Path: "example.com/b", Dir: filepath.Join(root, "b")}},
		{Dir: filepath.Join(root, "c"), Module: &goModule{Path: "example.com/c"}},
	})
	if err == nil {
		t.Fatal("three modules with no license passed")
	}
	for _, name := range []string{"example.com/a", "example.com/b", "example.com/c"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the error doesn't name %s: %v", name, err)
		}
	}
}

func TestNpmComponentsFollowsWhatShipsAndNothingElse(t *testing.T) {
	frontend := writeTree(t, map[string]string{
		"package.json": `{"name": "ours", "dependencies": {"ui": "1", "@scope/font": "1", "@wailsio/runtime": "3"}, "devDependencies": {"builder": "1"}}`,
		"node_modules/ui/package.json": `{"name": "ui", "version": "1.0.0", "dependencies": {"clock": "1"},
			"optionalDependencies": {"absent": "1"}, "peerDependencies": {"peer": "1", "unused": "1"}, "peerDependenciesMeta": {"unused": {"optional": true}}}`,
		"node_modules/ui/LICENSE":                         "ui",
		"node_modules/ui/node_modules/clock/package.json": `{"name": "clock", "version": "1.5.0", "dependencies": {"ui": "1"}}`,
		"node_modules/ui/node_modules/clock/LICENSE":      "the clock ui brought",
		"node_modules/clock/package.json":                 `{"name": "clock", "version": "2.0.0"}`,
		"node_modules/clock/LICENSE":                      "the clock something else uses",
		"node_modules/peer/package.json":                  `{"name": "peer", "version": "1.0.0"}`,
		"node_modules/peer/LICENSE":                       "peer",
		"node_modules/@scope/font/package.json":           `{"name": "@scope/font", "version": "5.0.0"}`,
		"node_modules/@scope/font/LICENSE":                "OFL",
		"node_modules/@wailsio/runtime/package.json":      `{"name": "@wailsio/runtime", "version": "3.0.0"}`,
		"node_modules/@wailsio/runtime/dist/id.js":        "// " + mitWords + "\nexport const id = 1;\n",
		"node_modules/unused/package.json":                `{"name": "unused", "version": "1.0.0"}`,
		"node_modules/builder/package.json":               `{"name": "builder", "version": "1.0.0"}`,
	})
	wails := component{name: "github.com/wailsapp/wails/v3", texts: []licenseText{{"LICENSE", "Wails"}, {"internal/x/LICENSE", "x"}}}

	got, err := npmComponents(frontend, []component{wails})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, c := range got {
		found = append(found, c.name+" "+c.version+" "+c.texts[0].body)
	}
	want := []string{"@scope/font 5.0.0 OFL", "@wailsio/runtime 3.0.0 Wails", "clock 1.5.0 the clock ui brought", "peer 1.0.0 peer", "ui 1.0.0 ui"}
	if !slices.Equal(found, want) {
		t.Fatalf("found %q, want %q", found, want)
	}
	if files := fileNames(got[1]); !slices.Equal(files, []string{"LICENSE", "dist/id.js"}) {
		t.Errorf("the runtime's licenses come from %q, want the module's own one and the one in id.js", files)
	}
	if len(wails.texts) != 2 || wails.texts[1].body != "x" {
		t.Errorf("the module's licenses became %v", wails.texts)
	}
}

func TestEveryNpmPackageThatCannotBeListedIsNamed(t *testing.T) {
	bare := func(name string) string { return `{"name": "` + name + `", "version": "1.0.0"}` }
	for name, c := range map[string]struct {
		files map[string]string
		want  []string
	}{
		"no license": {map[string]string{
			"package.json":                    `{"dependencies": {"ui": "1", "clock": "1"}}`,
			"node_modules/ui/package.json":    bare("ui"),
			"node_modules/clock/package.json": bare("clock"),
		}, []string{"ui", "clock"}},
		"not installed": {map[string]string{"package.json": `{"dependencies": {"ui": "1"}}`}, []string{"ui"}},
		"a license lent by a module that isn't linked": {map[string]string{
			"package.json": `{"dependencies": {"@wailsio/runtime": "3"}}`,
			"node_modules/@wailsio/runtime/package.json": bare("@wailsio/runtime"),
		}, []string{"@wailsio/runtime", "github.com/wailsapp/wails/v3"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := npmComponents(writeTree(t, c.files), nil)
			if err == nil {
				t.Fatal("it passed")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error doesn't name %s: %v", want, err)
				}
			}
		})
	}
}

// What the next release would ship, so that a dependency without a license fails here and not on the
// day the installer is built.
func TestEverythingTheAppShipsHasALicense(t *testing.T) {
	root, err := fetch.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if !fetch.Exists(filepath.Join(root, "frontend", "node_modules")) {
		t.Skip("frontend/node_modules isn't there: run npm ci in frontend")
	}
	components, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	shipped := map[string]component{}
	for _, c := range components {
		shipped[c.name] = c
	}
	for _, name := range []string{"Go standard library", "github.com/wailsapp/wails/v3", "modernc.org/sqlite", "react", "scheduler"} {
		if len(shipped[name].texts) == 0 {
			t.Errorf("%s isn't listed", name)
		}
	}
	for _, font := range []string{"@fontsource/barlow", "@fontsource/jetbrains-mono", "@fontsource/rajdhani"} {
		if c := shipped[font]; len(c.texts) == 0 || !strings.Contains(c.texts[0].body, "SIL OPEN FONT LICENSE Version 1.1") {
			t.Errorf("%s is listed without the Open Font License", font)
		}
	}
	for _, tool := range []string{"vite", "vitest", "typescript"} {
		if _, listed := shipped[tool]; listed {
			t.Errorf("%s is listed, and it doesn't ship", tool)
		}
	}

	notices := render(components)
	for _, c := range components {
		for _, text := range c.texts {
			if !strings.Contains(notices, text.body) {
				t.Errorf("the notices lack %s of %s", text.file, c.name)
			}
		}
	}
	if !strings.Contains(notices, "not affiliated with or endorsed by Valve") {
		t.Error("the notices don't say whose Dota 2 is")
	}
	again, err := collect(root)
	if err != nil {
		t.Fatal(err)
	}
	if render(again) != notices {
		t.Error("a second run wrote other notices")
	}
}

func TestAnUnreadableLicenseIsNotPassedOver(t *testing.T) {
	dir := writeTree(t, map[string]string{"LICENSE": "Copyright \xa9 someone"})
	if _, err := licenseFiles(dir, dir); err == nil || errors.Is(err, errNoLicense) {
		t.Fatalf("a license that isn't UTF-8 gave %v", err)
	}
}
