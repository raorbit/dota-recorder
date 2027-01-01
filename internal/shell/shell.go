// Package shell is the desktop half of the app: the Wails application, the system tray, toasts and
// the window's lifecycle. Only this package and cmd/dotarec may import Wails, so the core keeps
// building without it and the window can still move into its own process if it ever has to.
package shell

import (
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	"github.com/wailsapp/wails/v3/pkg/w32"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/procs"
	"github.com/raorbit/dota-recorder-go/internal/update"
)

// HiddenFlag starts the app in the tray with no window. The launch-at-login entry passes it.
const HiddenFlag = "--hidden"

// DryRunFlag ingests GSI and journals matches without ever starting OBS. It was how the app watched
// matches an installed 0.1.x was recording, while the two had folders and ports of their own. Under
// the identity they now share it can't run beside 0.1.x, dry run or not.
const DryRunFlag = "--dry-run"

// windowClass names the app's Win32 windows. scripts/spike-gate.ps1 finds the tray by it.
const windowClass = "DotarecWindow"

const (
	// memoryReleaseDelay gives WebView2's teardown time to finish before memory is handed back.
	memoryReleaseDelay = 2 * time.Second

	// trayHintDelay outlasts the gap between a window closing and the app's shutdown starting, when
	// both come from one quit.
	trayHintDelay = time.Second

	// startupSettleDelay outlasts the first run of a just-written exe (a fresh install or update),
	// when Windows maps about 50 MB of extra pages in during the first seconds and leaves them there.
	startupSettleDelay = 10 * time.Second
)

// debugBrowserArgs is empty except in `task dev` and `task build:debug`, which set it at link time
// to open a WebView2 debugging port. Wails blanks WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS, so the
// environment can't do it.
var debugBrowserArgs string

// Config is what the shell needs from main.
type Config struct {
	// Hidden starts in the tray without opening the window.
	Hidden bool
	// DryRun is set when the recorder only watches matches (DryRunFlag).
	DryRun bool
	// BridgeToken is handed to the renderer through the Host binding.
	BridgeToken string
	// Assets is the built frontend.
	Assets fs.FS
	// Icon is the tray icon, in .ico format.
	Icon []byte
	// WebviewDataDir is the WebView2 user data folder.
	WebviewDataDir string
	Logger         *slog.Logger
	// WailsLogger receives the framework's own log lines.
	WailsLogger *slog.Logger
	// OnShutdown runs while the app is quitting, before the process exits. It runs once, whichever
	// way the app goes: a quit, or a failure in Wails that ends the process.
	OnShutdown func()
	// OnFatal tells the user the app has to close: Wails hit an error it can't go on from, and ends
	// the process as soon as the shell hands it back. It runs after OnShutdown, on a thread of its
	// own, and not when the app was quitting anyway. The process, and Wails' single-instance lock
	// with it, lasts until it returns.
	OnFatal func(err error)
	// Status reads the recorder's live status for the background toasts. It reports false while the
	// recorder has nothing to say, which before it has started is always.
	Status func() (StatusReading, bool)
	// Prefs holds the preferences the shell owns: launch at sign-in and auto-update.
	Prefs *update.Prefs
}

// Shell owns the Wails application.
type Shell struct {
	app      *application.App
	notifier *notifications.NotificationService
	icon     []byte
	hidden   bool
	dryRun   bool
	log      *slog.Logger
	status   func() (StatusReading, bool)
	prefs    *update.Prefs

	// quitting is set once the app is on its way out, whatever started the quit. It is only set with
	// quitMu held, and a window is only handed to Wails with quitMu held, after a look at the flag:
	// Wails' shutdown empties its list of windows for good, and a window added after that panics.
	quitting atomic.Bool
	quitMu   sync.Mutex
	// done closes when the app shuts down.
	done chan struct{}

	// The ways out (fatal.go). shutdownOnce makes the quit's shutdown and a failure's the same one.
	onShutdown   func()
	onFatal      func(error)
	wailsLog     *slog.Logger
	shutdownOnce sync.Once
	failOnce     sync.Once
	// exit ends the process after a panic Wails would otherwise carry on from. Nil is os.Exit.
	exit func(code int)

	mu            sync.Mutex
	window        *application.WebviewWindow // nil whenever no window exists
	trayHintShown bool
	updater       Updater // nil in a build that can't update itself

	// placementMu guards where the window was when it last closed. It is never held across a call
	// into Wails: the close hook runs on the UI thread, and OpenWindow waits on that thread with mu.
	placementMu    sync.Mutex
	savedBounds    *rect
	savedMaximised bool
}

// New builds the application. It takes the single-instance lock, so a second launch signals the
// first and exits inside this call: main must not claim any ports before it.
func New(cfg Config) *Shell {
	s := newShell(cfg)
	s.app = application.New(s.appOptions(cfg))
	s.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, s.onStarted)
	return s
}

// newShell is the shell before Wails is built around it.
func newShell(cfg Config) *Shell {
	s := &Shell{
		notifier: notifications.New(),
		icon:     cfg.Icon,
		hidden:   cfg.Hidden,
		dryRun:   cfg.DryRun,
		log:      cfg.Logger,
		status:   cfg.Status,
		prefs:    cfg.Prefs,
		done:     make(chan struct{}),

		onShutdown: cfg.OnShutdown,
		onFatal:    cfg.OnFatal,
		wailsLog:   cfg.WailsLogger,
	}
	s.notifier.OnNotificationResponse(s.onToastResponse)
	return s
}

// appOptions is what Wails is told to build. It is apart from New, which takes the single-instance
// lock, so a test can check the shell's handlers really reach Wails.
func (s *Shell) appOptions(cfg Config) application.Options {
	return application.Options{
		Name:   appinfo.ProductName,
		Logger: cfg.WailsLogger,
		Assets: application.AssetOptions{Handler: application.AssetFileServerFS(cfg.Assets)},
		Services: []application.Service{
			application.NewService(&Host{shell: s, token: cfg.BridgeToken, log: cfg.Logger}),
			application.NewService(s.notifier),
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               appinfo.UniqueID,
			OnSecondInstanceLaunch: s.onSecondInstance,
		},
		Windows: application.WindowsOptions{
			WndClass:           windowClass,
			WndProcInterceptor: s.interceptMessage,
			// Closing the last window must not quit: the app's job is to keep running in the tray.
			DisableQuitOnLastWindowClosed: true,
			WebviewUserDataPath:           cfg.WebviewDataDir,
			AdditionalBrowserArgs:         strings.Fields(debugBrowserArgs),
		},
		OnShutdown:   s.shutdown,
		ErrorHandler: s.onWailsError,
		PanicHandler: s.onWailsPanic,
	}
}

// shutdown runs main's shutdown once, for a quit or for a failure in Wails that ends the process,
// whichever comes first. A second caller waits until the first one's has finished.
func (s *Shell) shutdown() {
	s.shutdownOnce.Do(func() {
		s.beginShutdown()
		if s.onShutdown != nil {
			s.onShutdown()
		}
	})
}

// beginShutdown marks the app as quitting. Only the tray's Quit and an update set the flag before
// Wails starts to shut down; the end of the Windows session and the installer closing the app's
// windows reach Wails directly, and this is where those are first seen.
func (s *Shell) beginShutdown() {
	s.markQuitting()
	close(s.done)
}

// markQuitting sets the quitting flag. It runs on the UI thread at the start of Wails' shutdown, so
// nothing may hold quitMu while waiting on that thread.
func (s *Shell) markQuitting() {
	s.quitMu.Lock()
	defer s.quitMu.Unlock()
	s.quitting.Store(true)
}

// wmEndSession is WM_ENDSESSION, which Windows sends once it has asked every app whether the session
// may end. Its wParam says whether it really does.
const wmEndSession = 0x0016

// interceptMessage sees every message to the app's windows before Wails does. Wails quits on any
// WM_ENDSESSION to its hidden window, including the one Windows sends when a shutdown, restart or
// sign-out is cancelled (another app held it up and the user chose Cancel, say), and the recorder
// would be gone for the rest of the session. That one is answered here and goes no further.
func (s *Shell) interceptMessage(_ uintptr, msg uint32, wParam, _ uintptr) (uintptr, bool) {
	if !endSessionCancelled(msg, wParam) {
		return 0, false
	}
	s.log.Info("shell: the shutdown or sign-out was cancelled, so the app keeps running")
	return 0, true
}

// endSessionCancelled reports a WM_ENDSESSION saying the session goes on. A real end, with wParam
// TRUE, still reaches Wails, which quits cleanly.
func endSessionCancelled(msg uint32, wParam uintptr) bool {
	return msg == wmEndSession && wParam == 0
}

// DryRun reports whether the recorder only watches matches.
func (s *Shell) DryRun() bool {
	return s.dryRun
}

// StartHidden keeps the window closed at launch, as the --hidden flag does. Call it before Run.
func (s *Shell) StartHidden() {
	s.hidden = true
}

// Run blocks until the app quits.
func (s *Shell) Run() error {
	return s.app.Run()
}

func (s *Shell) onStarted(*application.ApplicationEvent) {
	// The tray is built here rather than before Run so that SystemTray.New adds the icon before it
	// returns, which is what makes the "tray ready" line below a true launch-to-tray timestamp.
	tray := s.app.SystemTray.New()
	tray.SetIcon(s.icon)
	tray.SetTooltip(appinfo.ProductName)

	menu := application.NewMenu()
	menu.Add("Open").OnClick(func(*application.Context) { s.OpenWindow() })
	menu.AddSeparator()
	menu.Add("Quit").OnClick(func(*application.Context) { s.quit() })
	tray.SetMenu(menu)

	// Tray clicks arrive on the UI thread, and OpenWindow waits on that thread: it has to run elsewhere.
	tray.OnClick(func() { go s.OpenWindow() })

	s.log.Info("shell: tray ready")
	if !s.hidden {
		s.OpenWindow()
	}
	s.applyLaunchAtLogin()
	if s.status != nil {
		go s.watchStatus()
	}
	time.AfterFunc(startupSettleDelay, s.releaseMemoryIfIdle)
}

// onSecondInstance runs on Wails' single listener goroutine, which must never wait on the UI thread.
// The next launch's message lands on the UI thread and waits there for the listener to take it, and
// creating a window keeps the UI thread pumping those messages, so a burst of launches leaves each
// side waiting on the other: no window, a dead tray, and every later launch hung.
func (s *Shell) onSecondInstance(data application.SecondInstanceData) {
	if t, ok := secondLaunchToast(data.Args, s.dryRun); ok {
		s.log.Warn("shell: a later launch asked for the other mode", "args", data.Args, "dryRun", s.dryRun)
		go s.toast(t.id, t.title, t.body)
	}
	if slices.Contains(data.Args, HiddenFlag) {
		return
	}
	go s.OpenWindow()
}

// launchToast is a toast's id and text.
type launchToast struct{ id, title, body string }

// secondLaunchToast is what a later launch is told when the app already running isn't the kind it
// asked for. The launch exits either way, so without a word the user would believe it had started
// the app the way they asked, and the running app can't switch between recording and a dry run
// without quitting.
func secondLaunchToast(args []string, dryRun bool) (launchToast, bool) {
	asksForDryRun := slices.Contains(args, DryRunFlag)
	switch {
	case asksForDryRun && !dryRun:
		return launchToast{
			id:    "dry-run-refused",
			title: "Already running and recording",
			body:  appinfo.ProductName + " is already running and records matches itself, so it didn't start a dry run. Quit it from the tray first.",
		}, true
	case !asksForDryRun && dryRun:
		// From the Start menu, say. The dry run never starts OBS, so matches would go on being
		// journaled with no video while the user believes they are recorded.
		return launchToast{
			id:    "still-a-dry-run",
			title: "Running as a dry run, not recording",
			body:  "Quit it from the tray and start it again to record.",
		}, true
	}
	return launchToast{}, false
}

// OpenWindow brings the window to the front, creating it if none exists, unless the app has begun
// to quit. Call it off the UI thread.
func (s *Shell) OpenWindow() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.quitting.Load() {
		s.log.Info("shell: not opening the window, the app is quitting")
		return
	}
	if s.window != nil {
		if s.window.IsMinimised() {
			s.window.UnMinimise()
		}
		s.window.Show()
		s.window.Focus()
		return
	}
	width, height, minWidth, minHeight := s.defaultSize()
	options := application.WebviewWindowOptions{
		Name:                       "main",
		Title:                      appinfo.ProductName,
		Width:                      width,
		Height:                     height,
		MinWidth:                   minWidth,
		MinHeight:                  minHeight,
		BackgroundColour:           application.NewRGB(0x0e, 0x0f, 0x12),
		DefaultContextMenuDisabled: true,
		URL:                        "/",
	}
	bounds, maximised := s.restoredPlacement()
	if bounds != nil {
		options.InitialPosition = application.WindowXY
		options.X, options.Y, options.Width, options.Height = bounds.X, bounds.Y, bounds.Width, bounds.Height
	} else {
		// The size was cut to fit this display, and Windows might pick a smaller one.
		options.Screen = s.app.Screen.GetPrimary()
	}
	window := application.NewWindow(options)
	if !s.addWindow(window) {
		s.log.Info("shell: not opening the window, the app is quitting")
		return
	}
	window.Run()
	if maximised {
		// Not through StartState: Wails maximises first and positions second, which leaves a
		// maximised window pushed off the screen by the remembered offset. Maximising once the window
		// is in place also makes its restore size the remembered one.
		window.Maximise()
	}
	// A hook, because it runs before the window is destroyed. A listener runs after, when the window
	// can no longer say where it was.
	window.RegisterHook(events.Common.WindowClosing, func(*application.WindowEvent) { s.rememberPlacement(window) })
	window.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) { s.onWindowClosing(window) })
	s.window = window
}

// addWindow hands a new window to Wails unless the app has begun to quit, which is decided under
// the lock the quitting flag is set under. Wails' NewWithOptions adds a window and runs it in one
// call, and running it waits on the UI thread, where the shutdown that sets the flag runs: the lock
// can't be held across that, so the window is added here and run once the lock is let go.
func (s *Shell) addWindow(window *application.WebviewWindow) bool {
	s.quitMu.Lock()
	defer s.quitMu.Unlock()
	if s.quitting.Load() {
		return false
	}
	s.app.Window.Add(window)
	return true
}

// rememberPlacement records where the window is, for the one that replaces it. A maximised or
// minimised window is remembered at the place it restores to, so one maximised on another display
// comes back on that display. A window Win32 can't be asked about keeps everything remembered before,
// maximised or not: a second closing event for a window already torn down has no handle to ask, and
// must not undo what the first one recorded.
func (s *Shell) rememberPlacement(window *application.WebviewWindow) {
	p, ok := readPlacement(window)
	if !ok {
		return
	}
	physical, maximised := normalBounds(p)
	var bounds *rect
	// Converted the way Wails converts GetWindowRect for Bounds, so the rectangle is in the units a
	// window is created in and the work areas are measured in.
	b := s.app.Screen.PhysicalToDipRect(application.Rect{X: physical.X, Y: physical.Y, Width: physical.Width, Height: physical.Height})
	if b.Width > 0 && b.Height > 0 {
		bounds = &rect{X: b.X, Y: b.Y, Width: b.Width, Height: b.Height}
	}

	s.placementMu.Lock()
	defer s.placementMu.Unlock()
	s.savedMaximised = maximised
	if bounds != nil {
		s.savedBounds = bounds
	}
}

// readPlacement asks Win32 where the window is, where it restores to and which display it is on.
// All in one go on the UI thread, where the window's messages are handled, so its state can't change
// between the calls.
func readPlacement(window *application.WebviewWindow) (placement, bool) {
	type result struct {
		p  placement
		ok bool
	}
	r := application.InvokeSyncWithResult(func() result {
		hwnd := w32.HWND(uintptr(window.NativeWindow()))
		if hwnd == 0 {
			return result{}
		}
		wp := w32.WINDOWPLACEMENT{Length: uint32(unsafe.Sizeof(w32.WINDOWPLACEMENT{}))}
		if !w32.GetWindowPlacement(hwnd, &wp) {
			return result{}
		}
		info := w32.MONITORINFO{CbSize: uint32(unsafe.Sizeof(w32.MONITORINFO{}))}
		if !w32.GetMonitorInfo(w32.MonitorFromWindow(hwnd, w32.MONITOR_DEFAULTTONEAREST), &info) {
			return result{}
		}
		current := w32.GetWindowRect(hwnd)
		return result{p: placement{
			showCmd: wp.ShowCmd,
			flags:   wp.Flags,
			normal:  fromRECT(wp.RcNormalPosition),
			current: fromRECT(*current),
			monitor: fromRECT(info.RcMonitor),
			work:    fromRECT(info.RcWork),
		}, ok: true}
	})
	return r.p, r.ok
}

func fromRECT(r w32.RECT) rect {
	return rect{X: int(r.Left), Y: int(r.Top), Width: int(r.Right - r.Left), Height: int(r.Bottom - r.Top)}
}

// defaultSize returns the size a window opens at when none is remembered, and the smallest it can be
// made. Both are cut down to the primary display's work area: Wails centres a window without
// shrinking it, so one taller than the display opens with its title bar above the top edge.
func (s *Shell) defaultSize() (width, height, minWidth, minHeight int) {
	width, height, minWidth, minHeight = 1280, 820, 1024, 640
	if screen := s.app.Screen.GetPrimary(); screen != nil {
		area := rect{Width: screen.WorkArea.Width, Height: screen.WorkArea.Height}
		width, height = fitSize(width, height, area)
		minWidth, minHeight = fitSize(minWidth, minHeight, area)
	}
	return width, height, minWidth, minHeight
}

// restoredPlacement returns where the next window goes: the last one's rectangle if it still lands
// on a display, and whether to maximise it.
func (s *Shell) restoredPlacement() (*rect, bool) {
	s.placementMu.Lock()
	saved, maximised := s.savedBounds, s.savedMaximised
	s.placementMu.Unlock()

	var workAreas []rect
	for _, screen := range s.app.Screen.GetAll() {
		area := screen.WorkArea
		workAreas = append(workAreas, rect{X: area.X, Y: area.Y, Width: area.Width, Height: area.Height})
	}
	return restorableBounds(saved, workAreas), maximised
}

// onWindowClosing forgets the window. Wails destroys a window on close and tears down its WebView2
// controller with it, so the tray's next click builds a fresh one and nothing Chromium stays alive
// in between. That is the whole point of the idle footprint, and why the memory the window left
// behind is handed back shortly afterwards.
func (s *Shell) onWindowClosing(window *application.WebviewWindow) {
	s.mu.Lock()
	if s.window == window {
		s.window = nil
	}
	showHint := !s.trayHintShown && !s.quitting.Load()
	s.trayHintShown = s.trayHintShown || showHint
	s.mu.Unlock()

	if showHint {
		// A quit can close the window before the app's shutdown starts: the installer's taskkill asks
		// every window to close, and only the hidden one's closing quits the app. Saying the app is
		// still in the tray just as it goes would be wrong, so the hint waits a moment and asks again.
		showUnlessQuitting(trayHintDelay, s.quitting.Load, s.showTrayHint)
	}
	time.AfterFunc(memoryReleaseDelay, s.releaseMemoryIfIdle)
}

// showUnlessQuitting calls show after delay, unless the app has begun to quit by then.
func showUnlessQuitting(delay time.Duration, quitting func() bool, show func()) {
	time.AfterFunc(delay, func() {
		if !quitting() {
			show()
		}
	})
}

func (s *Shell) releaseMemoryIfIdle() {
	s.mu.Lock()
	windowOpen := s.window != nil
	s.mu.Unlock()
	if windowOpen {
		return
	}
	if err := procs.ReleaseMemory(); err != nil {
		s.log.Warn("shell: could not release memory", "err", err)
	}
}

// showTrayHint tells the user, once per run, that closing the window didn't quit the app.
func (s *Shell) showTrayHint() {
	s.toast("tray-hint", "Still running in the tray", appinfo.ProductName+" keeps running in the tray. Right-click its icon to quit.")
}

// toast shows a notification. One with the id of an earlier one replaces it rather than stacking.
// Each is logged, so the log shows what the user was told.
func (s *Shell) toast(id, title, body string) {
	s.log.Info("shell: notifying", "id", id, "title", title, "body", body)
	if err := s.notifier.SendNotification(notifications.NotificationOptions{ID: id, Title: title, Body: body}); err != nil {
		s.log.Warn("shell: could not show a notification", "id", id, "err", err)
	}
}

// onToastResponse brings the window back when a background toast is clicked: both of them ask the
// user to come and look.
func (s *Shell) onToastResponse(result notifications.NotificationResult) {
	if result.Error != nil {
		s.log.Warn("shell: could not read a notification response", "err", result.Error)
		return
	}
	if id := result.Response.ID; id == orphanToastID || id == lowDiskToastID {
		// Off whatever thread delivered the click: OpenWindow waits on the UI thread.
		go s.OpenWindow()
	}
}

// watchStatus feeds the recorder's status to the background toasts until the app shuts down.
func (s *Shell) watchStatus() {
	notifier := &backgroundNotifier{notify: s.toast}
	ticker := time.NewTicker(statusPollEvery)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case now := <-ticker.C:
			if reading, ok := s.status(); ok {
				notifier.onStatus(&reading, now)
			} else {
				notifier.onStatus(nil, now)
			}
		}
	}
}

func (s *Shell) quit() {
	s.markQuitting()
	s.app.Quit()
}
