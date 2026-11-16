package shell

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// How Wails v3.1.0 ends the process when it can't go on, from its source (pkg/application and
// internal/webview2):
//
//   - handleFatalError, on a window or tray that can't be created, WebView2 settings that can't be
//     applied and the like, hands ErrorHandler a *FatalError and calls os.Exit(1) as soon as it
//     returns. application.Fatal does the same.
//   - When a window's WebView2 controller can't be created at all, the WebView2 wrapper hands
//     ErrorHandler the plain error from (*edge.Chromium).errorCallback, and calls os.Exit(1) the
//     same way. The window is rebuilt at every open, so this is the likeliest one.
//   - A panic Wails recovers goes to PanicHandler. Wails' own handler, used when none is set, is
//     fatal like the rest; with one set, Wails carries on. A panic in a method the window called is
//     the exception: Wails turns it into a failed call and carries on either way.
//
// None of these runs OnShutdown. Without the handlers below the process just ended: the recorder's
// background work was cut off wherever it was, the database was left open, and nothing was said to
// the user. A live recording comes out as it does on a quit either way: OBS is ended (by the job
// object without the shutdown, by Supervisor.Stop with it), and the next launch links its file from
// the journal.
//
// Most of these run on the UI thread, which is then held until the process ends, so nothing here may
// wait on it: the shutdown is the recorder's own and never calls into Wails, and the dialog gets a
// thread of its own.
const (
	// webView2ExitFrame is the function that hands ErrorHandler a WebView2 failure and then ends the
	// process. Check it when Wails is upgraded.
	webView2ExitFrame = "github.com/wailsapp/wails/v3/internal/webview2/pkg/edge.(*Chromium).errorCallback"
	// boundMethodFrame is the frame a panic in a method the window called is recovered under.
	boundMethodFrame = "github.com/wailsapp/wails/v3/pkg/application.(*BoundMethod).Call"
)

// onWailsError is Wails' ErrorHandler. An error Wails can go on from is logged, as Wails would
// without a handler; one it ends the process after shuts the app down first.
func (s *Shell) onWailsError(err error) {
	if err == nil {
		return
	}
	var fatal *application.FatalError
	switch {
	case errors.As(err, &fatal):
		cause := fatal.Unwrap()
		if cause == nil {
			cause = errors.New("the window framework failed")
		}
		s.fail(cause)
	case calledFrom(webView2ExitFrame):
		s.fail(fmt.Errorf("WebView2 couldn't start for the window: %w", err))
	default:
		s.frameworkLog().Error(err.Error())
	}
}

// onWailsPanic is Wails' PanicHandler. A panic in a method the window called only fails that call,
// as without a handler. Any other one is fatal, as Wails' own handler makes it, but Wails carries
// on once a handler is set, so this ends the process itself, after the same shutdown.
func (s *Shell) onWailsPanic(details *application.PanicDetails) {
	if details == nil {
		return
	}
	cause := details.Error
	if cause == nil {
		cause = errors.New("unknown panic")
	}
	if strings.Contains(details.FullStackTrace, boundMethodFrame) {
		s.log.Error("shell: a call from the window panicked, so it failed", "err", cause, "stack", details.StackTrace)
		return
	}
	s.log.Error("shell: the window framework panicked", "err", cause, "stack", details.StackTrace)
	s.fail(fmt.Errorf("panic: %w", cause))
	s.exitProcess(1)
}

// fail shuts the app down for a failure Wails ends the process after, the same way a quit does: the
// recorder's background work stops, OBS is ended, leaving a live recording for the next launch to
// link from the journal, and the database is closed. Then, unless the app was quitting anyway, the
// user is told it is closing. It runs once; a second failure meanwhile waits for the first, then
// lets Wails end the process.
func (s *Shell) fail(cause error) {
	s.failOnce.Do(func() {
		wasQuitting := s.quitting.Load()
		s.log.Error("shell: the window framework failed, so the app has to close", "err", cause)
		s.shutdown()
		s.log.Info("shell: shut down after the failure")
		if s.onFatal != nil && !wasQuitting {
			// A message box pumps its thread's messages. On the UI thread that would run Wails' own
			// code again, in the middle of the failure it just had.
			onOwnThread(func() { s.onFatal(cause) })
		}
	})
}

func (s *Shell) exitProcess(code int) {
	if s.exit != nil {
		s.exit(code)
		return
	}
	os.Exit(code)
}

// frameworkLog is where Wails' own errors go, as they did before the shell took them over.
func (s *Shell) frameworkLog() *slog.Logger {
	if s.wailsLog != nil {
		return s.wailsLog
	}
	return s.log
}

// onOwnThread runs fn on a fresh OS thread and waits for it.
func onOwnThread(fn func()) {
	done := make(chan struct{})
	go func() {
		// Never unlocked, so the thread ends with the goroutine instead of going back to the pool.
		runtime.LockOSThread()
		defer close(done)
		fn()
	}()
	<-done
}

// calledFrom reports whether function is on the stack of whoever called the caller.
func calledFrom(function string) bool {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	for {
		frame, more := frames.Next()
		if frame.Function == function {
			return true
		}
		if !more {
			return false
		}
	}
}
