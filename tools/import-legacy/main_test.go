package main

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"

	"github.com/raorbit/dota-recorder-go/internal/appinfo"
	"github.com/raorbit/dota-recorder-go/internal/legacy"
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

// 0.1.x counts a drive's cap up to the drive's size and the Go app's folders add nothing, so raising
// retentionCapGb keeps the soak's recordings only while the recording drive can hold what the archive
// drives don't.
func TestTheMergeBackSaysWhetherRaisingTheCapKeepsEveryRecording(t *testing.T) {
	const gib = int64(1 << 30)
	// A 931 GB recording drive with a 900 GB cap and a 100 GB archive drive.
	budget := legacy.Budget{VideoDir: `D:\Dota2Rec`, ActiveBytes: 900 * gib, ArchiveBytes: 100 * gib, VideoDriveBytes: 931 * gib}
	cases := map[string]struct {
		stored int64
		want   []string
		not    []string
	}{
		"within the budget":           {stored: 990 * gib, want: []string{"deletes nothing"}, not: []string{"retentionCapGb"}},
		"over it, within the drive":   {stored: 1020 * gib, want: []string{"to 920 or more"}, not: []string{"-undo-merge-back"}},
		"over what the drive can add": {stored: 1060 * gib, want: []string{"can't make room", "931.0 GB", "-undo-merge-back", "star them"}, not: []string{"or more"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			advice := budgetAdvice(legacy.MergeResult{StoredBytes: c.stored, Budget: budget}, `C:\settings.json`)

			for _, want := range c.want {
				if !strings.Contains(advice, want) {
					t.Errorf("the advice doesn't say %q: %s", want, advice)
				}
			}
			for _, not := range c.not {
				if strings.Contains(advice, not) {
					t.Errorf("the advice says %q: %s", not, advice)
				}
			}
		})
	}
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
