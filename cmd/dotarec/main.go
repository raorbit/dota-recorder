// Command dotarec is the app: one process holding the recorder core, the tray and, while it is open,
// the window.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/raorbit/dota-recorder-go/build"
	"github.com/raorbit/dota-recorder-go/frontend"
	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/bridge"
	"github.com/raorbit/dota-recorder-go/internal/core"
	"github.com/raorbit/dota-recorder-go/internal/logging"
	"github.com/raorbit/dota-recorder-go/internal/setup"
	"github.com/raorbit/dota-recorder-go/internal/shell"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

func main() {
	os.Exit(run())
}

func run() int {
	logDir, err := appinfo.LogDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dotarec:", err)
		showStartupFailure(err, "", "")
		return 1
	}
	logger, wailsLogger, logFile := logging.New(logDir)
	defer logFile.Close()

	if err := serve(logger, wailsLogger, logDir); err != nil {
		var updating *updatingInstead
		if errors.As(err, &updating) {
			logger.Info("dotarec: exiting for the update", "version", updating.version)
			return 0
		}
		logger.Error("dotarec: exiting", "err", err)
		// Only a newer version can put right a start that fails, and only this start can fetch it.
		installing, newer := rescueByUpdating(logger)
		if installing {
			return 1
		}
		// On a hidden launch too: that is the one nobody would otherwise notice.
		showStartupFailure(err, logDir, newer)
		return 1
	}
	return 0
}

// keepCrashTrace sends what the runtime prints as the process dies, from a panic nothing recovered or
// a fatal error in any goroutine, to a file beside the log, and says so when the last run left one.
// A crash ends the recording with the app, and the release build has no stderr to print it to. It
// reports whether the last run crashed.
func keepCrashTrace(logger *slog.Logger, logDir string) (lastRunCrashed bool) {
	file, lastCrash, err := logging.OpenCrashFile(logDir)
	if lastCrash != "" {
		logger.Warn("dotarec: the last run crashed, and the runtime's account of it is kept", "file", lastCrash)
	}
	if err != nil {
		logger.Warn("dotarec: a crash in this run won't leave a trace", "err", err)
		return lastCrash != ""
	}
	// SetCrashOutput keeps a duplicate of the handle, so this one can go.
	defer file.Close()
	if err := debug.SetCrashOutput(file, debug.CrashOptions{}); err != nil {
		logger.Warn("dotarec: a crash in this run won't leave a trace", "err", err)
	}
	return lastCrash != ""
}

func serve(logger, wailsLogger *slog.Logger, logDir string) error {
	logger.Info("dotarec: starting", "version", appinfo.Version, "pid", os.Getpid())
	if keepCrashTrace(logger, logDir) {
		// A version that crashes at every start never reaches its updater's first check, two minutes
		// in. So after a crash the newer version is looked for first, and installed if there is one.
		if installing, version := rescueByUpdating(logger); installing {
			return &updatingInstead{version: version}
		}
	}

	webviewData, err := appinfo.WebviewDataDir()
	if err != nil {
		return err
	}
	token, err := bridge.NewToken()
	if err != nil {
		return fmt.Errorf("mint the bridge token: %w", err)
	}
	options, err := recorderOptions(logger)
	if err != nil {
		return err
	}
	// Before anything opens the data folder, a dry run included: that too runs crash recovery on it.
	if err := soakStillToMergeBack(appinfo.IsInstalledBuild(), options.DataDir, options.DatabasePath, os.Getenv); err != nil {
		return err
	}
	options.BridgeToken = token
	// The preferences the shell owns live beside the settings, in a file of their own.
	prefs := update.NewPrefs(options.DataDir)

	servers := &loopbackServers{log: logger}
	var recorder *core.Core
	status := func() (shell.StatusReading, bool) {
		if recorder == nil {
			return shell.StatusReading{}, false
		}
		return statusReading(recorder.Status()), true
	}
	updates, stopUpdates := context.WithCancel(context.Background())
	defer stopUpdates()
	// Once, whichever way the app goes: its own quit, or a failure after the recorder has started,
	// which would otherwise leave OBS and the recorder's loops running until the process exits.
	shutdown := sync.OnceFunc(func() {
		stopUpdates()
		// The listeners first, so no frame reaches a recorder that's closing.
		servers.shutdown()
		if recorder != nil {
			recorder.Shutdown()
		}
	})
	app := shell.New(shell.Config{
		Hidden:         slices.Contains(os.Args[1:], shell.HiddenFlag),
		DryRun:         options.DryRun,
		BridgeToken:    token,
		Assets:         frontend.Assets(),
		Icon:           build.Icon,
		WebviewDataDir: webviewData,
		Logger:         logger,
		WailsLogger:    wailsLogger,
		OnShutdown:     shutdown,
		Status:         status,
		Prefs:          prefs,
		// Wails ends the process right after a failure it can't go on from, with no shutdown of its
		// own. The shell has run the one above by then.
		OnFatal: func(err error) { showFatalFailure(err, logDir) },
	})
	// Only now: shell.New exits a second launch, which must never get as far as the database, crash
	// recovery or these ports.
	//
	// The ports come before the recorder. This app's data folder and its ports are the ones 0.1.x
	// uses, the single-instance lock only knows this app, and a running 0.1.x holds both ports. So a
	// launch beside it stops here, with the port named in the dialog, before it has opened the
	// database 0.1.x is writing or run crash recovery on a recording 0.1.x is in the middle of. A
	// request that arrives before the recorder is up waits for it.
	bridgeListener, err := servers.listen("bridge", appinfo.BridgePort)
	if err != nil {
		return err
	}
	gsiListener, err := servers.listen("gsi", appinfo.GSIPort)
	if err != nil {
		servers.shutdown()
		return err
	}
	// After an unattended update the new version comes back the way the old one was: in the tray.
	// Read only now. A second launch has exited inside shell.New, so it can't use the marker up, and
	// a launch beside a running 0.1.x has stopped at the ports: that one must not take 0.1.x's
	// preferences either, or the copy made then would stand for good and miss a change the user
	// makes in 0.1.x before the real hand-over.
	legacyUserData, err := appinfo.LegacyUserDataDir()
	if err != nil {
		logger.Warn("dotarec: 0.1.x's own folder can't be found, so nothing is taken over from it", "err", err)
	}
	if adoptLegacyShellState(logger, options.DataDir, legacyUserData, time.Now()) {
		app.StartHidden()
	}
	recorder, err = core.Start(options)
	if err != nil {
		servers.shutdown()
		return err
	}
	defer shutdown()
	servers.serve("bridge", bridgeListener, recorder.BridgeHandler())
	servers.serve("gsi", gsiListener, recorder.GSIHandler())
	startUpdater(updates, logger, app, prefs, options.DataDir, status)
	return app.Run()
}

// adoptLegacyShellState takes over what 0.1.x's Electron shell kept in a folder of its own,
// legacyDir, and this app keeps in dataDir, and reports whether this launch should stay in the tray.
// It matters once, on the first launch after an install has updated into this app:
//
//   - app-prefs.json (launch at sign-in, auto-update) is copied across when this app has none. The
//     shell reads it when it starts, so this has to run before then.
//   - A fresh relaunch-hidden marker means the update was installed unattended, by either app, and the
//     window stays closed. 0.1.x wrote its marker in its own folder, this app's updater writes it in
//     dataDir. Both are read and removed, so one left behind can't hide a later launch.
//
// Nothing else in legacyDir is read, and nothing but the marker is removed from it. A blank legacyDir
// skips it.
func adoptLegacyShellState(logger *slog.Logger, dataDir, legacyDir string, now time.Time) (startHidden bool) {
	startHidden = update.ConsumeRelaunchHiddenMarker(dataDir, now)
	if legacyDir == "" {
		return startHidden
	}
	switch copied, err := update.AdoptLegacyPrefs(dataDir, legacyDir); {
	case err != nil:
		logger.Warn("dotarec: could not take over 0.1.x's preferences; launch at sign-in and auto-update start from their defaults", "err", err)
	case copied:
		logger.Info("dotarec: took over 0.1.x's launch-at-sign-in and auto-update preferences", "from", legacyDir)
	}
	if update.ConsumeRelaunchHiddenMarker(legacyDir, now) {
		logger.Info("dotarec: 0.1.x installed this version unattended, staying in the tray")
		startHidden = true
	}
	return startHidden
}

// statusReading picks out what the shell reads of the recorder: the background toasts and the gates
// in front of an update.
func statusReading(status bridge.StatusSnapshot) shell.StatusReading {
	reading := shell.StatusReading{Recording: status.OBS.Recording, FSMState: status.FSM.State, OBSWanted: status.OBS.Wanted}
	reading.CaptureBlack = status.OBS.CaptureBlack
	if problem := status.Problem; problem != nil {
		reading.Problem = problem.Reason
		if problem.MatchID != nil {
			reading.ProblemMatchID = *problem.MatchID
		}
	}
	reading.PendingDeletes = len(status.Deletes.MatchIDs) + len(status.Deletes.ClipIDs)
	if low := status.Storage.LowDisk; low != nil {
		reading.LowDisk = &shell.LowDiskReading{FreeBytes: low.FreeBytes, ObservedAtMs: low.ObservedAtMs}
	}
	return reading
}

func recorderOptions(logger *slog.Logger) (core.Options, error) {
	dataDir, err := appinfo.DataDir()
	if err != nil {
		return core.Options{}, err
	}
	database, err := appinfo.DatabasePath()
	if err != nil {
		return core.Options{}, err
	}
	videoDir, err := appinfo.DefaultVideoDir()
	if err != nil {
		return core.Options{}, err
	}
	obsDir, err := appinfo.OBSDir()
	if err != nil {
		return core.Options{}, err
	}
	return core.Options{
		DataDir:         dataDir,
		DatabasePath:    database,
		DefaultVideoDir: videoDir,
		OBSRoot:         obsDir,
		OBSSource:       appinfo.BundledOBSDir(),
		OBSVersion:      appinfo.OBSVersion,
		FFmpegPath:      appinfo.FFmpegPath(),
		GSIPort:         appinfo.GSIPort,
		SteamRegistry:   setup.WindowsRegistry{},
		ProgramFilesX86: os.Getenv("ProgramFiles(x86)"),
		DryRun:          slices.Contains(os.Args[1:], shell.DryRunFlag),
		BridgeOrigins:   bridge.DefaultOrigins,
		Version:         appinfo.Version,
		Logger:          logger,
	}, nil
}

// loopbackServers runs the app's HTTP servers. Binding to 127.0.0.1 keeps them off the LAN and away
// from the Windows Firewall prompt.
type loopbackServers struct {
	log     *slog.Logger
	servers []*http.Server
	// held are the ports opened and not yet served.
	held []net.Listener
}

// listen opens a loopback port without answering on it yet, so the app can hold its ports before it
// touches its data. serve answers on it, and shutdown lets go of one that was never served.
func (l *loopbackServers) listen(name string, port int) (net.Listener, error) {
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, &listenError{name: name, port: port, err: err}
	}
	l.held = append(l.held, listener)
	return listener, nil
}

// serve answers on a port listen opened.
func (l *loopbackServers) serve(name string, listener net.Listener, handler http.Handler) {
	l.held = slices.DeleteFunc(l.held, func(held net.Listener) bool { return held == listener })
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ErrorLog:          slog.NewLogLogger(l.log.Handler(), slog.LevelWarn),
	}
	l.servers = append(l.servers, server)
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			l.log.Error("dotarec: server stopped", "server", name, "err", err)
		}
	}()
	l.log.Info("dotarec: listening", "server", name, "address", listener.Addr().String())
}

func (l *loopbackServers) shutdown() {
	for _, listener := range l.held {
		if err := listener.Close(); err != nil {
			l.log.Warn("dotarec: closing a port that was never served", "err", err)
		}
	}
	l.held = nil
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, server := range l.servers {
		if err := server.Shutdown(ctx); err != nil {
			l.log.Warn("dotarec: server shutdown", "err", err)
		}
	}
}
