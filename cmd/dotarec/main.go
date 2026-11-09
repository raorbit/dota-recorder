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
	"slices"
	"strconv"
	"time"

	"github.com/raorbit/dota-recorder-go/build"
	"github.com/raorbit/dota-recorder-go/frontend"
	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/bridge"
	"github.com/raorbit/dota-recorder-go/internal/core"
	"github.com/raorbit/dota-recorder-go/internal/logging"
	"github.com/raorbit/dota-recorder-go/internal/shell"
)

// dryRunFlag ingests GSI and journals matches without ever starting OBS, so the app can watch matches
// that the installed 0.1.x is recording.
const dryRunFlag = "--dry-run"

func main() {
	os.Exit(run())
}

func run() int {
	logDir, err := appinfo.LogDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dotarec:", err)
		return 1
	}
	logger, wailsLogger, logFile := logging.New(logDir)
	defer logFile.Close()

	if err := serve(logger, wailsLogger); err != nil {
		logger.Error("dotarec: exiting", "err", err)
		return 1
	}
	return 0
}

func serve(logger, wailsLogger *slog.Logger) error {
	logger.Info("dotarec: starting", "version", appinfo.Version, "pid", os.Getpid())

	webviewData, err := appinfo.WebviewDataDir()
	if err != nil {
		return err
	}
	token, err := bridge.NewToken()
	if err != nil {
		return fmt.Errorf("mint the bridge token: %w", err)
	}
	api, err := bridge.New(bridge.Options{
		Token:   token,
		Version: appinfo.Version,
		Origins: bridge.DefaultOrigins,
		Logger:  logger,
	})
	if err != nil {
		return err
	}

	options, err := recorderOptions(logger)
	if err != nil {
		return err
	}

	servers := &loopbackServers{log: logger}
	var recorder *core.Core
	app := shell.New(shell.Config{
		Hidden:         slices.Contains(os.Args[1:], shell.HiddenFlag),
		BridgeToken:    token,
		Assets:         frontend.Assets(),
		Icon:           build.Icon,
		WebviewDataDir: webviewData,
		Logger:         logger,
		WailsLogger:    wailsLogger,
		OnShutdown: func() {
			// The listeners first, so no frame reaches a recorder that's closing.
			servers.shutdown()
			if recorder != nil {
				recorder.Shutdown()
			}
		},
	})

	// Only now: shell.New exits a second launch, which must never get as far as the database, crash
	// recovery or these ports.
	recorder, err = core.Start(options)
	if err != nil {
		return err
	}
	if err := servers.start("bridge", appinfo.BridgePort, api); err != nil {
		return err
	}
	if err := servers.start("gsi", appinfo.GSIPort, recorder.GSIHandler()); err != nil {
		return err
	}
	return app.Run()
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
		DryRun:          slices.Contains(os.Args[1:], dryRunFlag),
		Logger:          logger,
	}, nil
}

// loopbackServers runs the app's HTTP servers. Binding to 127.0.0.1 keeps them off the LAN and away
// from the Windows Firewall prompt.
type loopbackServers struct {
	log     *slog.Logger
	servers []*http.Server
}

func (l *loopbackServers) start(name string, port int, handler http.Handler) error {
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for %s: %w", name, err)
	}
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
	l.log.Info("dotarec: listening", "server", name, "address", address)
	return nil
}

func (l *loopbackServers) shutdown() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, server := range l.servers {
		if err := server.Shutdown(ctx); err != nil {
			l.log.Warn("dotarec: server shutdown", "err", err)
		}
	}
}
