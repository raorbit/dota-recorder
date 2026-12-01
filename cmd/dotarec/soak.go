package main

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	// soakDataDirName is the data folder of the build that ran beside 0.1.x during the soak, next
	// to this app's own in the user's config folder.
	soakDataDirName = "dota-recorder-go"
	// mergedBackSuffix is what tools/import-legacy -merge-back adds to the name of the copy it keeps
	// of 0.1.x's database (mergeBackupSuffix in internal/legacy).
	mergedBackSuffix = ".before-merge"
	// afterSoakEnv, set to anything, starts a build from a source tree on a machine where the soak
	// was never merged back.
	afterSoakEnv = "DOTAREC_AFTER_SOAK"
)

// soakNotMergedBack is why a build from a source tree won't start on a machine that ran the soak.
type soakNotMergedBack struct {
	soakDir, dataDir string
}

func (e *soakNotMergedBack) Error() string {
	return fmt.Sprintf("this is a build from a source tree, and the library of the build that ran beside 0.1.x is still in %s "+
		"with nothing of it merged back. Started now, this build would open 0.1.x's library in %s and run recovery, retention "+
		"and the archiver on it while the recordings made beside 0.1.x are not in it. Merge them back first "+
		"(docs/M5-soak-and-cutover.md, step 2), or set %s=1 to start anyway",
		e.soakDir, e.dataDir, afterSoakEnv)
}

// soakStillToMergeBack keeps a build from a source tree off 0.1.x's library on a machine where the
// soak ran and was not merged back.
//
// Since the cut-over this app's data folder is 0.1.x's, and a running 0.1.x holds the ports, which
// stops a launch beside it. A 0.1.x that is closed stops nothing. On the machine that ran the soak
// it is closed, the recorder there is a build started from a source tree, and that build has been
// rebuilt from main before. One rebuilt from a main that has the cut-over would open the real
// library before the soak's recordings are in it. An installed copy is the hand-over itself and is
// not held back: the runbook puts the merge before it, and nothing here can check that it ran when
// the soak recorded nothing.
func soakStillToMergeBack(installed bool, dataDir, databasePath string, getenv func(string) string) error {
	if installed || getenv(afterSoakEnv) != "" {
		return nil
	}
	soakDir := filepath.Join(filepath.Dir(dataDir), soakDataDirName)
	for _, needed := range []string{
		filepath.Join(soakDir, filepath.Base(databasePath)), // the soak ran here
		databasePath, // and there is a library of 0.1.x's to keep it from
	} {
		if info, err := os.Stat(needed); err != nil || !info.Mode().IsRegular() {
			return nil
		}
	}
	if _, err := os.Stat(databasePath + mergedBackSuffix); err == nil {
		return nil
	}
	return &soakNotMergedBack{soakDir: soakDir, dataDir: dataDir}
}
