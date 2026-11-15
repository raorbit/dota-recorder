package main

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
)

// runValue is a Run key holding, or not holding, this app's value.
type runValue struct {
	err error
}

func (r runValue) StringValue(root registry.Key, path, name string) (string, error) {
	if root != registry.CURRENT_USER || path != runKeyPath || name != appinfo.ProductName {
		return "", registry.ErrNotExist
	}
	if r.err != nil {
		return "", r.err
	}
	return `"C:\Users\someone\AppData\Local\Programs\dota-recorder-go\dotarec.exe" --hidden`, nil
}

// The merge makes 0.1.x's library point at this app's files, so this app must not start again at the
// next sign-in and run its retention over them.
func TestTheMergeBackWaitsUntilThisAppNoLongerStartsAtSignIn(t *testing.T) {
	cases := map[string]struct {
		key     runValue
		refused bool
	}{
		"set to start at sign-in":          {runValue{}, true},
		"set, but not as a plain string":   {runValue{err: registry.ErrUnexpectedType}, true},
		"uninstalled or launch turned off": {runValue{err: registry.ErrNotExist}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := refuseWhileStartedAtSignIn(c.key)

			if c.refused != (err != nil) {
				t.Fatalf("err = %v, want refused %v", err, c.refused)
			}
			if c.refused && !strings.Contains(err.Error(), "Uninstall it first") {
				t.Errorf("the refusal doesn't say what to do: %v", err)
			}
		})
	}
}
