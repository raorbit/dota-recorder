package shell

import (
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
