package shell

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/windows"
)

// fatalProbe is a shell wired as main wires it, counting what its ways out do.
type fatalProbe struct {
	shell   *Shell
	options application.Options
	logs    *bytes.Buffer

	mu          sync.Mutex
	shutdowns   int
	dialogs     []error
	dialogTID   uint32
	exits       []int
	shutdownTID uint32
}

func newFatalProbe(t *testing.T) *fatalProbe {
	t.Helper()
	p := &fatalProbe{logs: &bytes.Buffer{}}
	logger := slog.New(slog.NewTextHandler(p.logs, nil))
	cfg := Config{
		Assets:      fstest.MapFS{},
		Logger:      logger,
		WailsLogger: logger,
		OnShutdown: func() {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.shutdowns++
			p.shutdownTID = windows.GetCurrentThreadId()
		},
		OnFatal: func(err error) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.dialogs = append(p.dialogs, err)
			p.dialogTID = windows.GetCurrentThreadId()
		},
	}
	p.shell = newShell(cfg)
	p.shell.exit = func(code int) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.exits = append(p.exits, code)
	}
	p.options = p.shell.appOptions(cfg)
	return p
}

func (p *fatalProbe) counts() (shutdowns, dialogs, exits int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shutdowns, len(p.dialogs), len(p.exits)
}

// onUIThread runs fn on a goroutine locked to an OS thread of its own, as Wails calls its handlers
// on the UI thread, with the window lock held the whole time. A handler that waited on the window,
// or on that thread, never returns.
func onUIThread(t *testing.T, s *Shell, fn func()) (tid uint32) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	done := make(chan uint32)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		fn()
		done <- windows.GetCurrentThreadId()
	}()
	select {
	case tid = <-done:
		return tid
	case <-time.After(5 * time.Second):
		t.Fatal("the handler waited on the UI thread, which never comes back to it")
		return 0
	}
}

// Wails calls os.Exit(1) the moment its ErrorHandler returns a *FatalError, so the recorder has to be
// shut down inside it, the same once-only way a quit does it, and the user told.
func TestAFatalErrorShutsTheAppDownOnceAndSaysSo(t *testing.T) {
	p := newFatalProbe(t)
	uiThread := onUIThread(t, p.shell, func() {
		p.options.ErrorHandler(fmt.Errorf("unable to initialise WebView2 for window: %w", &application.FatalError{}))
	})

	if shutdowns, dialogs, _ := p.counts(); shutdowns != 1 || dialogs != 1 {
		t.Fatalf("after a fatal error: %d shutdowns and %d dialogs, want 1 and 1", shutdowns, dialogs)
	}
	if !p.shell.quitting.Load() {
		t.Error("the app doesn't count as quitting after it shut down")
	}
	if p.shutdownTID != uiThread {
		t.Error("the shutdown didn't run before the handler handed the thread back to Wails")
	}
	if p.dialogTID == uiThread {
		t.Error("the dialog ran on the UI thread, where its message loop would run Wails' code again")
	}
	if p.dialogs[0] == nil {
		t.Error("the dialog was given no error to show")
	}

	// Wails' own shutdown, or a second failure, finds it done.
	p.options.OnShutdown()
	p.options.ErrorHandler(&application.FatalError{})
	if shutdowns, dialogs, exits := p.counts(); shutdowns != 1 || dialogs != 1 || exits != 0 {
		t.Fatalf("afterwards: %d shutdowns, %d dialogs, %d exits, want 1, 1 and 0 (Wails exits itself)", shutdowns, dialogs, exits)
	}
}

// A failure while the app was quitting anyway loses nothing, and a dialog saying it closed would only
// alarm the user.
func TestAFailureDuringAQuitShutsDownWithoutADialog(t *testing.T) {
	p := newFatalProbe(t)
	p.shell.quitting.Store(true) // the tray's Quit, or an update
	p.options.ErrorHandler(&application.FatalError{})
	if shutdowns, dialogs, _ := p.counts(); shutdowns != 1 || dialogs != 0 {
		t.Fatalf("%d shutdowns and %d dialogs, want 1 and 0", shutdowns, dialogs)
	}
}

// Wails reports plenty it goes on from, and those must not close the app.
func TestAnErrorWailsGoesOnFromIsOnlyLogged(t *testing.T) {
	p := newFatalProbe(t)
	p.options.ErrorHandler(errors.New("error setting window icon"))
	if shutdowns, dialogs, exits := p.counts(); shutdowns != 0 || dialogs != 0 || exits != 0 {
		t.Fatalf("%d shutdowns, %d dialogs, %d exits for an error Wails goes on from", shutdowns, dialogs, exits)
	}
	if !strings.Contains(p.logs.String(), "error setting window icon") {
		t.Errorf("the error wasn't logged: %q", p.logs.String())
	}
}

// With a PanicHandler set Wails carries on after a panic, where its own handler ended the process.
// The app keeps that ending, after a clean shutdown, except for a panic in a method the window
// called, which Wails only ever turns into a failed call.
func TestAPanicEndsTheAppCleanlyUnlessACallFromTheWindowPanicked(t *testing.T) {
	inCall := newFatalProbe(t)
	inCall.options.PanicHandler(&application.PanicDetails{
		Error:          errors.New("index out of range"),
		FullStackTrace: "goroutine 7 [running]:\n" + boundMethodFrame + ".func1()\n\t/wails/bindings.go:315\n",
	})
	if shutdowns, dialogs, exits := inCall.counts(); shutdowns != 0 || dialogs != 0 || exits != 0 {
		t.Fatalf("a panicking call from the window: %d shutdowns, %d dialogs, %d exits, want none", shutdowns, dialogs, exits)
	}

	elsewhere := newFatalProbe(t)
	elsewhere.options.PanicHandler(&application.PanicDetails{
		Error:          errors.New("nil pointer dereference"),
		FullStackTrace: "goroutine 1 [running]:\ngithub.com/wailsapp/wails/v3/pkg/application.(*App).handleWindowEvent()\n",
	})
	if shutdowns, dialogs, exits := elsewhere.counts(); shutdowns != 1 || dialogs != 1 || exits != 1 {
		t.Fatalf("any other panic: %d shutdowns, %d dialogs, %d exits, want 1 each", shutdowns, dialogs, exits)
	}
	if elsewhere.exits[0] != 1 {
		t.Errorf("exit code %d, want 1", elsewhere.exits[0])
	}
}

func TestTheStackSaysWhoCalled(t *testing.T) {
	if !probeCaller("github.com/raorbit/dota-recorder-go/internal/shell.TestTheStackSaysWhoCalled") {
		t.Error("the test that called through the probe wasn't found on the stack")
	}
	if probeCaller(webView2ExitFrame) {
		t.Error("found the WebView2 exit on a stack it isn't on")
	}
}

func probeCaller(function string) bool { return calledFrom(function) }

// The frames fatal.go looks for, and what Wails does around its handlers, were read in Wails v3.1.0's
// source. Another version needs them checked again.
func TestTheFatalPathsWereReadForThisWailsVersion(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mod), "github.com/wailsapp/wails/v3 v3.1.0\n") && !strings.Contains(string(mod), "github.com/wailsapp/wails/v3 v3.1.0\r\n") {
		t.Fatal("Wails isn't v3.1.0 any more: check fatal.go's frames and the fatal paths it lists against the new version's source, then update this test")
	}
}
