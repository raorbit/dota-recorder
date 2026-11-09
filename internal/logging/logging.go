// Package logging builds the app's loggers: log/slog text lines into one size-capped file.
package logging

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	fileName = "dotarec.log"

	// One 10 MB file plus one rotated backup, so the log can never pass 20 MB on disk.
	maxFileMB  = 10
	maxBackups = 1
)

// New returns the app's logger, a warnings-only logger for the Wails framework (which logs every
// asset it serves at info level), and the closer that flushes the shared file on exit. Lines are
// mirrored to stderr so `task dev` shows them; a windowsgui build has no stderr and drops that copy.
func New(dir string) (app, framework *slog.Logger, closer io.Closer) {
	file := &lumberjack.Logger{
		Filename:   filepath.Join(dir, fileName),
		MaxSize:    maxFileMB,
		MaxBackups: maxBackups,
		LocalTime:  true,
	}
	output := io.MultiWriter(file, os.Stderr)
	app = slog.New(slog.NewTextHandler(output, nil))
	framework = slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return app, framework, file
}
