package main

import (
	"context"
	"log/slog"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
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
