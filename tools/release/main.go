// Command release prepares and checks a GitHub release, so a release the updater can't use is never
// uploaded.
//
//	go run ./tools/release checksums [-dir bin]
//	go run ./tools/release verify [-dir bin] [-tag vX.Y.Z] [-latest X.Y.Z] [-allow-small]
//
// checksums writes the two files a release carries beside this version's installer: checksums.txt for
// this app's updater, and latest.yml for the electron-updater inside 0.1.x. verify lists every problem
// it finds and, when there are none, prints the gh command that publishes the release. It never calls
// gh or the network: the caller passes the pushed tag and the latest published version.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/raorbit/dota-recorder-go/tools/internal/fetch"
)

const usage = `usage:
  go run ./tools/release checksums [-dir bin]
  go run ./tools/release verify [-dir bin] [-tag vX.Y.Z] [-latest X.Y.Z] [-allow-small]`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	root, err := fetch.RepoRoot()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := flags.String("dir", "bin", "the folder holding the installer, relative to the repo root")

	switch args[0] {
	case "checksums":
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		version, err := readVersion(root)
		if err != nil {
			return err
		}
		sums, err := writeChecksums(resolve(root, *dir), version)
		if err != nil {
			return err
		}
		fmt.Println("Wrote", sums)
		yml, err := writeLatestYML(resolve(root, *dir), version, time.Now())
		if err != nil {
			return err
		}
		fmt.Println("Wrote", yml)
		return nil

	case "verify":
		tag := flags.String("tag", "", "the pushed tag, which must be v plus the version")
		latest := flags.String("latest", "", "the latest published version, which this one must be newer than")
		allowSmall := flags.Bool("allow-small", false, "skip the installer size floor (for tests)")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		opts := options{root: root, dir: resolve(root, *dir), tag: *tag, latest: *latest, allowSmall: *allowSmall}
		rel, problems := verify(opts)
		if len(problems) > 0 {
			fmt.Fprintf(os.Stderr, "Release verification failed (%d):\n", len(problems))
			for _, p := range problems {
				fmt.Fprintln(os.Stderr, "  -", p)
			}
			return errors.New("the release is not fit to publish")
		}
		fmt.Printf("Release %s verified. Publish it with:\n\n  %s\n", rel.version, publishCommand(rel, *dir))
		return nil
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], usage)
}

func resolve(root, dir string) string {
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(root, dir)
}
