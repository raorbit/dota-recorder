package main

import (
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// listenError is a port the app couldn't open, kept apart so the startup dialog can name the port.
type listenError struct {
	name string
	port int
	err  error
}

func (e *listenError) Error() string { return fmt.Sprintf("listen for %s: %v", e.name, e.err) }
func (e *listenError) Unwrap() error { return e.err }

// showStartupFailure tells the user the app couldn't start. A launch at sign-in has no window, so
// without this the process would vanish while the user believes it is recording.
func showStartupFailure(err error, logDir, newer string) {
	showFailure(startupFailureMessage(err, logDir, newer))
}

// showFatalFailure tells the user the app has to close while it runs, for the same reason: it mostly
// sits in the tray, and nobody would see it go.
func showFatalFailure(err error, logDir string) {
	showFailure(fatalFailureMessage(err, logDir))
}

func showFailure(message string) {
	// A NUL would end the text early, and UTF16PtrFromString refuses one.
	text, _ := windows.UTF16PtrFromString(strings.ReplaceAll(message, "\x00", ""))
	caption, _ := windows.UTF16PtrFromString(appinfo.ProductName)
	_, _ = windows.MessageBox(0, text, caption, windows.MB_OK|windows.MB_ICONERROR|windows.MB_TOPMOST|windows.MB_SETFOREGROUND)
}

// startupFailureMessage is what the startup dialog says: the cause in plain words where it is known,
// the error itself, and where the log is. newer is a version that exists and wasn't installed, blank
// when there is none: with auto-update off, or after its download failed, the user has to fetch it.
func startupFailureMessage(err error, logDir, newer string) string {
	var b strings.Builder
	b.WriteString(appinfo.ProductName + " couldn't start, so it isn't recording.\n\n")
	if cause := plainCause(err); cause != "" {
		b.WriteString(cause + "\n\n")
	}
	b.WriteString("What went wrong: " + err.Error())
	writeLogDir(&b, logDir)
	if newer != "" {
		b.WriteString("\n\nVersion " + newer + " is available and may fix this: " +
			update.ReleaseNotesURL(appinfo.ReleaseOwner, appinfo.ReleaseRepo, newer))
	}
	return b.String()
}

// fatalFailureMessage is what the dialog says when the app has to close while it runs: that it has
// stopped recording and what to do, then the error and where the log is. The process ends only once
// the dialog is closed, and until then it still holds the single-instance lock, so a launch made
// meanwhile only reaches this one and exits. The dialog says to start the app after closing it.
func fatalFailureMessage(err error, logDir string) string {
	var b strings.Builder
	b.WriteString(appinfo.ProductName + " ran into an error it couldn't recover from and has stopped recording. It closes when you close this message; start it again after that to go on recording.\n\n")
	b.WriteString("What went wrong: " + err.Error())
	writeLogDir(&b, logDir)
	return b.String()
}

func writeLogDir(b *strings.Builder, logDir string) {
	if logDir != "" {
		b.WriteString("\n\nThe log in " + logDir + " has the details.")
	}
}

func plainCause(err error) string {
	var listen *listenError
	switch {
	case errors.As(err, &listen) && errors.Is(err, windows.WSAEADDRINUSE):
		return fmt.Sprintf("Port %d is in use. Another program has it: an older Dota 2 Recorder (0.1.x) that is still running, or this app under another Windows account.", listen.port)
	case errors.As(err, &listen) && errors.Is(err, windows.WSAEACCES):
		return fmt.Sprintf("Windows won't let it use port %d. The port may sit in a range Windows keeps for itself (Hyper-V and WSL reserve some), or another program may hold it.", listen.port)
	case errors.As(err, &listen):
		return fmt.Sprintf("It couldn't open port %d.", listen.port)
	case strings.Contains(err.Error(), "database"):
		return "Its database couldn't be opened or brought up to date. The disk may be full, or another program may have the database open."
	}
	return ""
}
