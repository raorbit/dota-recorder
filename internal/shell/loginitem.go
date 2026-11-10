package shell

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/registry"
)

// runKeyPath is where Windows keeps the programs a user starts at sign-in.
const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// runKey is the part of the registry the login item writes, as a seam for tests.
type runKey interface {
	Set(name, command string) error
	Delete(name string) error
}

// loginCommand is what Windows runs at sign-in. The flag starts the app in the tray, so signing in
// doesn't put a window on the screen.
func loginCommand(exe string) string {
	return `"` + exe + `" ` + HiddenFlag
}

// applyLoginItem makes the Run key match the preference. It runs on every launch as well as on a
// change, so an entry that has drifted, or that points at an older install path, is put right.
func applyLoginItem(key runKey, name, exe string, enabled bool) error {
	if enabled {
		if err := key.Set(name, loginCommand(exe)); err != nil {
			return fmt.Errorf("register the app to start at sign-in: %w", err)
		}
		return nil
	}
	if err := key.Delete(name); err != nil {
		return fmt.Errorf("stop the app starting at sign-in: %w", err)
	}
	return nil
}

// userRunKey is the real Run key of the signed-in user.
type userRunKey struct{}

func (userRunKey) Set(name, command string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	return key.SetStringValue(name, command)
}

func (userRunKey) Delete(name string) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	// No entry is what was asked for.
	if err := key.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}
