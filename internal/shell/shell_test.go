package shell

import (
	"log/slog"
	"testing"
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
