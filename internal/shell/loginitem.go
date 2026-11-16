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
	// Has reports whether the key holds an entry by that name.
	Has(name string) (bool, error)
}

// loginCommand is what Windows runs at sign-in. The flag starts the app in the tray, so signing in
// doesn't put a window on the screen. A dry run signs in as a dry run: the entry is rewritten at every
// launch, so it always starts the app the way it last ran, and a dry run must not come back after a
// restart as a run that records beside 0.1.x.
func (s *Shell) loginCommand(exe string) string {
	command := `"` + exe + `" ` + HiddenFlag
	if s.dryRun {
		command += " " + DryRunFlag
	}
	return command
}

// applyLoginItem makes the Run key match the preference, with command as the entry. It runs on every
// launch as well as on a change, so an entry that has drifted, or that points at an older install
// path or the other mode, is put right.
func applyLoginItem(key runKey, name, command string, enabled bool) error {
	if enabled {
		if err := key.Set(name, command); err != nil {
			return fmt.Errorf("register the app to start at sign-in: %w", err)
		}
		return nil
	}
	if err := key.Delete(name); err != nil {
		return fmt.Errorf("stop the app starting at sign-in: %w", err)
	}
	return nil
}

// switchLoginItem is applyLoginItem for a change the user asked for, and returns whether the app now
// starts at sign-in, which is what the Run key holds whether or not the change took. A write that
// failed leaves the key as it was, so when it can't even be read the answer is the old state, the
// opposite of the one asked for.
func switchLoginItem(key runKey, name, command string, enabled bool) (bool, error) {
	err := applyLoginItem(key, name, command, enabled)
	if err == nil {
		return enabled, nil
	}
	if has, readErr := key.Has(name); readErr == nil {
		return has, err
	}
	return !enabled, err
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

func (userRunKey) Has(name string) (bool, error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false, err
	}
	defer key.Close()
	if _, _, err := key.GetValue(name, nil); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
