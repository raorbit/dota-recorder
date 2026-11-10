package update

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// liveController wires a Controller to a fake GitHub with its real feed and downloader. Install only
// records the path: no test ever runs a downloaded file.
type liveController struct {
	c        *Controller
	dir      string
	states   chan State
	mu       sync.Mutex
	installs []string
}

func newLiveController(t *testing.T, g *fakeGitHub, current string) *liveController {
	t.Helper()
	l := &liveController{dir: t.TempDir(), states: make(chan State, 1024)}
	c, err := NewController(Options{
		CurrentVersion: current,
		Owner:          testOwner,
		Repo:           testRepo,
		FeedBaseURL:    g.srv.URL,
		HTTPClient:     g.srv.Client(),
		DownloadDir:    l.dir,
		PrefsDir:       t.TempDir(),
		Busy:           func(context.Context) Busy { return NotBusy },
		IdleForInstall: func(context.Context) bool { return false },
		Install: func(path string) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.installs = append(l.installs, path)
			return nil
		},
		OnState: func(s State) { l.states <- s },
		// Timers never fire on their own here; the test checks by hand.
		AfterFunc: func(time.Duration, func()) func() { return func() {} },
	})
	if err != nil {
		t.Fatal(err)
	}
	l.c = c
	t.Cleanup(c.stop)
	return l
}

// waitFor reads state changes until one has the wanted status, failing on a deadline rather than
// sleeping.
func (l *liveController) waitFor(t *testing.T, want Status) State {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case s := <-l.states:
			if s.Status == want {
				return s
			}
		case <-deadline:
			t.Fatalf("never reached %q; now %+v", want, l.c.State())
		}
	}
}

func TestAManualCheckDownloadsAndVerifiesAgainstTheFeed(t *testing.T) {
	installer := bytes.Repeat([]byte("setup"), 100_000)
	g := newFakeGitHub(t, "v1.3.0", installer)
	l := newLiveController(t, g, "1.2.0")

	l.c.Check(context.Background())
	got := l.waitFor(t, StatusDownloaded)
	if got != (State{Status: StatusDownloaded, Version: "1.3.0", NotesURL: notes("1.3.0")}) {
		t.Fatalf("state = %+v", got)
	}
	path := filepath.Join(l.dir, InstallerName("1.3.0"))
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, installer) {
		t.Fatalf("installer on disk: err = %v, %d bytes", err, len(data))
	}

	l.c.InstallNow()
	if len(l.installs) != 1 || l.installs[0] != path {
		t.Fatalf("installs = %v, want %s", l.installs, path)
	}
}

func TestAChecksumMismatchIsAnErrorAndNeverInstalls(t *testing.T) {
	g := newFakeGitHub(t, "v1.3.0", []byte("the real installer"))
	g.assets[InstallerName("1.3.0")] = []byte("something else entirely")
	l := newLiveController(t, g, "1.2.0")

	l.c.Check(context.Background())
	got := l.waitFor(t, StatusError)
	if got.Error == "" {
		t.Fatal("the error has no message")
	}
	l.c.InstallNow()
	if len(l.installs) != 0 {
		t.Fatal("installed a download that failed verification")
	}
	if entries, _ := os.ReadDir(l.dir); len(entries) != 0 {
		t.Fatalf("left %d files in the download folder", len(entries))
	}
}

func TestAnInstallerAlreadyOnDiskIsReusedWithoutDownloading(t *testing.T) {
	installer := []byte("staged by an earlier run")
	g := newFakeGitHub(t, "v1.3.0", installer)
	l := newLiveController(t, g, "1.2.0")
	if err := os.WriteFile(filepath.Join(l.dir, InstallerName("1.3.0")), installer, 0o644); err != nil {
		t.Fatal(err)
	}

	l.c.Check(context.Background())
	l.waitFor(t, StatusDownloaded)
	if n := g.hits(InstallerName("1.3.0")); n != 0 {
		t.Fatalf("downloaded the installer %d times", n)
	}
}

func TestRunRemovesInstallersThatAreAlreadyInstalled(t *testing.T) {
	g := newFakeGitHub(t, "v1.2.0", []byte("x"))
	l := newLiveController(t, g, "1.2.0")
	for _, name := range []string{InstallerName("1.1.0"), InstallerName("1.2.0"), InstallerName("1.3.0"), InstallerName("1.0.0") + partialSuffix} {
		if err := os.WriteFile(filepath.Join(l.dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.c.Run(ctx)

	entries, _ := os.ReadDir(l.dir)
	if len(entries) != 1 || entries[0].Name() != InstallerName("1.3.0") {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("left %v, want only the 1.3.0 installer", names)
	}
}
