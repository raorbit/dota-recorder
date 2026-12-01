package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/raorbit/dota-recorder-go/internal/core"
)

const testLogDir = `C:\Users\someone\AppData\Roaming\dota-recorder\log`

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

func TestAPortAnotherProgramHoldsIsNamedInTheStartupDialog(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port

	servers := &loopbackServers{log: discardLogger()}
	_, err = servers.listen("bridge", port)
	if err == nil {
		servers.shutdown()
		t.Fatal("listened on a port another socket holds")
	}
	message := startupFailureMessage(err, testLogDir, "")
	for _, want := range []string{"isn't recording", fmt.Sprintf("Port %d is in use", port), "0.1.x", "another Windows account", testLogDir} {
		if !strings.Contains(message, want) {
			t.Errorf("the dialog doesn't say %q:\n%s", want, message)
		}
	}
}

// This app's ports are 0.1.x's, and so is its data folder. The launch holds both ports before it
// opens the database, so that a 0.1.x still running stops it there; a port is then held from listen
// on, answers once it is served, and is free again after shutdown.
func TestAPortIsHeldFromListenOnAndServedLater(t *testing.T) {
	servers := &loopbackServers{log: discardLogger()}
	listener, err := servers.listen("bridge", 0)
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if second, err := net.Listen("tcp", address); err == nil {
		second.Close()
		servers.shutdown()
		t.Fatal("another socket could take the port before it was served")
	}

	servers.serve("bridge", listener, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	response, err := http.Get("http://" + address + "/")
	if err != nil {
		servers.shutdown()
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Errorf("status = %d, want the handler's 204", response.StatusCode)
	}

	servers.shutdown()
	again, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("the port is still taken after shutdown: %v", err)
	}
	again.Close()
}

// A launch that fails after it took its ports, on a database that won't open, say, has to let go of
// them: the dialog it then shows stays up until someone closes it.
func TestAPortThatWasNeverServedIsFreeAfterShutdown(t *testing.T) {
	servers := &loopbackServers{log: discardLogger()}
	listener, err := servers.listen("gsi", 0)
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()

	servers.shutdown()

	again, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("the port is still taken after shutdown: %v", err)
	}
	again.Close()
}

// Hyper-V and WSL reserve port ranges, and a bind inside one fails with access denied.
func TestAReservedPortIsToldApartFromOneInUse(t *testing.T) {
	err := &listenError{name: "gsi", port: 3223, err: &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", windows.WSAEACCES)}}
	message := startupFailureMessage(err, testLogDir, "")
	if !strings.Contains(message, "port 3223") || !strings.Contains(message, "reserve") {
		t.Errorf("the dialog doesn't name a reserved port:\n%s", message)
	}
	if strings.Contains(message, "is in use") {
		t.Errorf("the dialog blames a program for a reserved port:\n%s", message)
	}
}

func TestADatabaseThatWontOpenIsNamedInTheStartupDialog(t *testing.T) {
	dir := t.TempDir()
	recorder, err := core.Start(core.Options{
		DataDir: dir,
		// A folder where the database file should be.
		DatabasePath:    dir,
		DefaultVideoDir: filepath.Join(dir, "videos"),
		DryRun:          true,
		Logger:          discardLogger(),
	})
	if err == nil {
		recorder.Shutdown()
		t.Fatal("the recorder started on a database that is a folder")
	}
	message := startupFailureMessage(err, testLogDir, "")
	if !strings.Contains(message, "database couldn't be opened") || !strings.Contains(message, err.Error()) {
		t.Errorf("the dialog doesn't name the database:\n%s", message)
	}
}

func TestAnUnknownFailureStillReachesTheStartupDialog(t *testing.T) {
	message := startupFailureMessage(errors.New("mint the bridge token: no entropy"), "", "")
	if !strings.Contains(message, "isn't recording") || !strings.Contains(message, "mint the bridge token: no entropy") {
		t.Errorf("the dialog lost the error:\n%s", message)
	}
	if strings.Contains(message, "The log in") {
		t.Errorf("the dialog points at a log folder it doesn't have:\n%s", message)
	}
}

// The app mostly sits in the tray, so when Wails ends it the dialog is the only sign it has gone.
// The process ends only once the dialog is closed, and holds the single-instance lock until then, so
// a launch made while it is up only reaches the dying app. The dialog has to say to start the app
// after closing it, not that it has already closed.
func TestAFailureWhileRunningSaysTheAppClosesWithTheMessage(t *testing.T) {
	message := fatalFailureMessage(errors.New("WebView2 couldn't start for the window: 0x80070005"), testLogDir)
	for _, want := range []string{"stopped recording", "closes when you close this message", "start it again after that", "0x80070005", testLogDir} {
		if !strings.Contains(message, want) {
			t.Errorf("the dialog doesn't say %q:\n%s", want, message)
		}
	}
	for _, wrong := range []string{"and closed", "couldn't start, so"} {
		if strings.Contains(message, wrong) {
			t.Errorf("the dialog says %q, which isn't so while it is up:\n%s", wrong, message)
		}
	}
}
