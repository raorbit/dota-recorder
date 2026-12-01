package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// soakMachine lays out the two data folders of a machine: 0.1.x's, which is this app's since the
// cut-over, and the soak build's beside it. Each has a database when its flag says so.
func soakMachine(t *testing.T, library, soak, mergedBack bool) (dataDir, databasePath string) {
	t.Helper()
	config := t.TempDir()
	dataDir = filepath.Join(config, "dota-recorder")
	databasePath = filepath.Join(dataDir, "dota-recorder.sqlite")
	touch := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if library {
		touch(databasePath)
	}
	if soak {
		touch(filepath.Join(config, soakDataDirName, "dota-recorder.sqlite"))
	}
	if mergedBack {
		touch(databasePath + mergedBackSuffix)
	}
	return dataDir, databasePath
}

func noEnv(string) string { return "" }

// On the machine that ran the soak, 0.1.x is closed and the recorder is a build started from a
// source tree. Rebuilt from a main that has the cut-over, it would open 0.1.x's library with the
// soak's recordings still outside it.
func TestABuildFromASourceTreeStaysOffTheLibraryUntilTheSoakIsMergedBack(t *testing.T) {
	dataDir, database := soakMachine(t, true, true, false)

	err := soakStillToMergeBack(false, dataDir, database, noEnv)

	var held *soakNotMergedBack
	if !errors.As(err, &held) {
		t.Fatalf("err = %v, want the start held back", err)
	}
	for _, want := range []string{soakDataDirName, dataDir, "step 2", afterSoakEnv} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the message has no %q:\n%s", want, err)
		}
	}
}

func TestNothingElseIsHeldBack(t *testing.T) {
	cases := map[string]struct {
		installed, library, soak, mergedBack bool
		env                                  string
	}{
		"an installed copy, which is the hand-over itself": {installed: true, library: true, soak: true},
		"a machine that never ran the soak":                {library: true},
		"a machine with no library of 0.1.x's":             {soak: true},
		"a soak that was merged back":                      {library: true, soak: true, mergedBack: true},
		"someone who says to start anyway":                 {library: true, soak: true, env: "1"},
		"a new machine":                                    {},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dataDir, database := soakMachine(t, c.library, c.soak, c.mergedBack)
			getenv := func(key string) string {
				if key == afterSoakEnv {
					return c.env
				}
				return ""
			}
			if err := soakStillToMergeBack(c.installed, dataDir, database, getenv); err != nil {
				t.Errorf("held back: %v", err)
			}
		})
	}
}
