package shell

import (
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// Wails hands every later launch to one listener goroutine, and the launch after it waits on the UI
// thread until the listener is free. The window lock stands in for the UI thread here: it is held for
// the whole test, so a handler that opens the window in line never returns.
func TestASecondLaunchNeverWaitsForTheWindow(t *testing.T) {
	s := &Shell{}
	s.mu.Lock() // never released: the window it would let open needs a running app

	returned := make(chan struct{})
	go func() {
		s.onSecondInstance(application.SecondInstanceData{})
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("the second-launch handler waited for the window, which can hold the UI thread forever")
	}
}

// Windows sends WM_ENDSESSION with wParam FALSE when a shutdown or sign-out is called off, and Wails
// quits on any WM_ENDSESSION. Only that one may be held back.
func TestOnlyACancelledEndOfSessionIsHeldBackFromWails(t *testing.T) {
	const (
		wmClose           = 0x0010
		wmQueryEndSession = 0x0011
		endSessionLogoff  = 0x80000000
	)
	cases := []struct {
		name   string
		msg    uint32
		wParam uintptr
		want   bool
	}{
		{"a cancelled shutdown", wmEndSession, 0, true},
		{"a shutdown that goes ahead", wmEndSession, 1, false},
		{"a sign-out that goes ahead", wmEndSession, endSessionLogoff, false},
		{"the question before it", wmQueryEndSession, 0, false},
		{"a close", wmClose, 0, false},
	}
	for _, c := range cases {
		if got := endSessionCancelled(c.msg, c.wParam); got != c.want {
			t.Errorf("%s: held back = %v, want %v", c.name, got, c.want)
		}
	}

	s := &Shell{log: slog.New(slog.DiscardHandler)}
	if code, handled := s.interceptMessage(0, wmEndSession, 0, 0); !handled || code != 0 {
		t.Errorf("a cancelled shutdown reached Wails (handled %v, code %d)", handled, code)
	}
	if _, handled := s.interceptMessage(0, wmEndSession, 1, 0); handled {
		t.Error("a real shutdown never reached Wails, which is what quits the app cleanly")
	}
}

// A later launch can't turn a running app into a dry run, so asking for one is answered, not folded in.
func TestADryRunLaunchIntoARecordingAppIsTurnedAway(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		dryRun bool
		want   bool
	}{
		{"a dry run asked of an app that records", []string{DryRunFlag}, false, true},
		{"the same, hidden", []string{HiddenFlag, DryRunFlag}, false, true},
		{"a dry run asked of a dry run", []string{DryRunFlag}, true, false},
		{"a plain launch", nil, false, false},
		{"a plain launch into a dry run", []string{HiddenFlag}, true, false},
	}
	for _, c := range cases {
		if got := dryRunRefused(c.args, c.dryRun); got != c.want {
			t.Errorf("%s: turned away = %v, want %v", c.name, got, c.want)
		}
	}
}

// The end of the Windows session and the installer's taskkill quit the app without going through the
// tray's Quit, so the shutdown hook is where the shell learns it is going.
func TestTheShutdownHookMarksTheAppAsQuitting(t *testing.T) {
	s := &Shell{done: make(chan struct{})}
	s.beginShutdown()
	if !s.quitting.Load() || s.IdleInTray() {
		t.Fatal("the app still counts as running after its shutdown began")
	}
	select {
	case <-s.done:
	default:
		t.Fatal("the background work was not told to stop")
	}
}

// The window can close a moment before the shutdown that closed it is seen, so the tray hint asks
// again before it is shown.
func TestTheTrayHintIsDroppedWhenTheAppQuitsJustAfterTheWindowCloses(t *testing.T) {
	const delay = 50 * time.Millisecond
	for name, quitsMeanwhile := range map[string]bool{"a quit": true, "a plain close": false} {
		t.Run(name, func(t *testing.T) {
			var quitting atomic.Bool
			shown := make(chan struct{}, 1)
			showUnlessQuitting(delay, quitting.Load, func() { shown <- struct{}{} })
			if quitsMeanwhile {
				quitting.Store(true)
			}
			select {
			case <-shown:
				if quitsMeanwhile {
					t.Fatal("the hint said the app is still in the tray as it quit")
				}
			case <-time.After(delay + time.Second):
				if !quitsMeanwhile {
					t.Fatal("closing the window never showed the hint")
				}
			}
		})
	}
}

// The handlers above only matter if Wails is given them, and each test of a handler alone would
// still pass with its line in the options gone.
func TestWailsIsGivenTheShellsHandlers(t *testing.T) {
	shutDown := false
	s := &Shell{log: slog.New(slog.DiscardHandler), done: make(chan struct{})}
	options := s.appOptions(Config{Assets: fstest.MapFS{}, OnShutdown: func() { shutDown = true }})

	intercept := options.Windows.WndProcInterceptor
	if intercept == nil {
		t.Fatal("no message interceptor, so a cancelled shutdown quits the app")
	}
	if _, handled := intercept(0, wmEndSession, 0, 0); !handled {
		t.Error("the interceptor Wails is given lets a cancelled shutdown through")
	}
	if !options.Windows.DisableQuitOnLastWindowClosed {
		t.Error("closing the window would quit the app")
	}
	if options.SingleInstance == nil || options.SingleInstance.OnSecondInstanceLaunch == nil {
		t.Error("a second launch would start a second app")
	}
	options.OnShutdown()
	if !shutDown || !s.quitting.Load() {
		t.Errorf("the shutdown hook ran main's shutdown = %v and marked the app quitting = %v", shutDown, s.quitting.Load())
	}
}
