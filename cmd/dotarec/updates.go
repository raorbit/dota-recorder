package main

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/shell"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// startUpdater builds the self-updater, hands it to the shell and starts its loop. A development
// build gets none: it has no release version to compare, and updating it would replace a build folder
// with an install. Nor does a dry run: the new version would start as a normal run that records, and
// the window says why there are no updates. A failure here is logged and the app runs on without
// updates.
func startUpdater(ctx context.Context, logger *slog.Logger, app *shell.Shell, prefs *update.Prefs, dataDir string, status func() (shell.StatusReading, bool)) {
	if app.DryRun() {
		logger.Info("dotarec: a dry run, so it won't update itself")
		return
	}
	if !appinfo.IsInstalledBuild() {
		logger.Info("dotarec: a development build, so it won't update itself", "version", appinfo.Version)
		return
	}
	downloads, err := appinfo.UpdatesDir()
	if err != nil {
		logger.Warn("dotarec: no folder for updates, so it won't update itself", "err", err)
		return
	}
	updater, err := update.NewController(update.Options{
		CurrentVersion: appinfo.Version,
		Owner:          appinfo.ReleaseOwner,
		Repo:           appinfo.ReleaseRepo,
		DownloadDir:    downloads,
		Prefs:          prefs,
		Busy:           func(context.Context) update.Busy { return shell.UpdateBusy(status()) },
		IdleForInstall: func(context.Context) bool { return app.IdleForInstall(status()) },
		Install:        app.InstallUpdate,
		Relaunch:       update.FileRelaunchMarker{Dir: dataDir},
		OnState:        app.EmitUpdateState,
		Logger:         logger,
	})
	if err != nil {
		logger.Warn("dotarec: could not set up the updater, so it won't update itself", "err", err)
		return
	}
	app.SetUpdater(updater)
	go updater.Run(ctx)
}

// updatingInstead is why a start ended without the app running and without a failure to show: a
// newer version is being installed in its place.
type updatingInstead struct{ version string }

func (u *updatingInstead) Error() string {
	return "version " + u.version + " is being installed instead of starting this one"
}

const (
	// rescueTimeout bounds a rescue from the check to the installer's start. The download is most
	// of it.
	rescueTimeout = 15 * time.Minute
	// rescuePoll is how often a rescue looks at the download it waits for.
	rescuePoll = 250 * time.Millisecond
)

// rescueByUpdating looks for a newer release and installs it, for a start that failed or that follows
// a crash. It reports whether an installer was started, in which case this process only has to exit,
// and otherwise the newer version it found and didn't install, blank when there is none.
//
// The updater runs only in an app that has started. A release that can't start on some machine, or
// that crashes there before its first check two minutes in, could otherwise never be put right by a
// later one, and after the hand-over from 0.1.x no older app is left to do it. So before such a start
// gives up, and before one that follows a crash goes on, it asks once.
//
// A dry run and a development build have no updater and get no rescue. The user's choice not to
// update by itself holds here too: the version is offered in the failure message instead.
func rescueByUpdating(logger *slog.Logger) (installing bool, offered string) {
	if slices.Contains(os.Args[1:], shell.DryRunFlag) || !appinfo.IsInstalledBuild() {
		return false, ""
	}
	dataDir, err := appinfo.DataDir()
	if err != nil {
		return false, ""
	}
	downloads, err := appinfo.UpdatesDir()
	if err != nil {
		return false, ""
	}
	hidden := slices.Contains(os.Args[1:], shell.HiddenFlag)
	ctx, cancel := context.WithTimeout(context.Background(), rescueTimeout)
	defer cancel()
	return rescue(ctx, update.Options{
		CurrentVersion: appinfo.Version,
		Owner:          appinfo.ReleaseOwner,
		Repo:           appinfo.ReleaseRepo,
		DownloadDir:    downloads,
		PrefsDir:       dataDir,
		Install: func(installer string) error {
			// A launch nobody is watching comes back the same way.
			if hidden {
				update.WriteRelaunchHiddenMarker(dataDir, time.Now())
			}
			err := procs.StartDetached(installer, "/S", "/UPDATE")
			if err != nil && hidden {
				update.ClearRelaunchHiddenMarker(dataDir)
			}
			return err
		},
		Logger: logger,
	}, rescuePoll)
}

// rescue is rescueByUpdating with the updater's options handed in. It sets the gates itself: the
// recorder isn't running, so nothing is being recorded and nobody is using the app.
func rescue(ctx context.Context, opts update.Options, poll time.Duration) (installing bool, offered string) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	started := false
	install := opts.Install
	opts.Install = func(installer string) error {
		err := install(installer)
		started = err == nil
		return err
	}
	opts.Busy = func(context.Context) update.Busy { return update.NotBusy }
	opts.IdleForInstall = func(context.Context) bool { return true }
	updater, err := update.NewController(opts)
	if err != nil {
		logger.Warn("dotarec: could not look for a newer version", "err", err)
		return false, ""
	}
	running, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		updater.Run(running)
		close(ended)
	}()
	defer func() {
		stop()
		<-ended
	}()

	state := updater.Check(ctx)
	waiting := func() bool {
		switch state.Status {
		case update.StatusChecking, update.StatusDownloading:
			return true
		case update.StatusAvailable:
			// With auto-update on, the download is about to start.
			return updater.AutoUpdate()
		}
		return false
	}
	for waiting() {
		select {
		case <-ctx.Done():
			logger.Warn("dotarec: gave up waiting for the newer version to download", "version", state.Version)
			return false, state.Version
		case <-time.After(poll):
		}
		state = updater.State()
	}
	switch state.Status {
	case update.StatusDownloaded:
		updater.InstallNow()
		if started {
			logger.Info("dotarec: installing a newer version in place of this one", "version", state.Version)
			return true, state.Version
		}
		return false, state.Version
	case update.StatusAvailable:
		return false, state.Version
	case update.StatusError:
		logger.Warn("dotarec: looking for a newer version failed", "err", state.Error)
	}
	return false, ""
}
