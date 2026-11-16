// Package logging builds the app's loggers: log/slog text lines into one size-capped file.
package logging

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	fileName = "dotarec.log"

	// crashFileName takes what the Go runtime prints when the process dies of a panic nothing
	// recovered or of a fatal error. A windowsgui build has no stderr, so without it a crash would
	// only show as a log that stops.
	crashFileName = "dotarec-crash.log"
	// lastCrashFileName keeps the trace a crashed run left, moved aside at the next start. Each run
	// writes at most one trace, since it ends the process, so the two files never hold more than two.
	lastCrashFileName = "dotarec-crash.last.log"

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

// OpenCrashFile opens an empty file in dir for the runtime's crash output, which the caller hands to
// debug.SetCrashOutput. lastCrash is where the previous run's trace now is, blank unless that run
// crashed. A clean run leaves the file empty, so anything in it at the next start is a crash, and it
// is moved aside, over any older one, rather than appended to.
func OpenCrashFile(dir string) (file *os.File, lastCrash string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, crashFileName)
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		last := filepath.Join(dir, lastCrashFileName)
		if err := os.Rename(path, last); err != nil {
			// Opening the file again would empty it, and the trace in it is the only one.
			return nil, path, fmt.Errorf("move the last run's crash trace aside: %w", err)
		}
		lastCrash = last
	}
	file, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, lastCrash, err
	}
	return file, lastCrash, nil
}
